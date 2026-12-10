package node

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/finn-freitag/modelbox/internal/fsutil"
	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// PKIDir is the credentials directory inside data_dir.
const PKIDir = "pki"

// tokenHashFile records which enrollment token produced the current
// credentials, so a new token in the config triggers re-enrollment.
const tokenHashFile = "enroll-token.sha256"

// ErrEnrollRejected wraps enrollment failures retrying cannot fix (invalid,
// used or expired token).
var ErrEnrollRejected = errors.New("enrollment rejected")

// LoadOrEnroll returns the node credentials from dataDir/pki, enrolling
// first if there are none or the configured token differs from the one
// used before. Network errors are retried with backoff until ctx ends.
func LoadOrEnroll(ctx context.Context, a *Agent) (*pki.NodeCredentials, error) {
	dir := filepath.Join(a.cfg.DataDir, PKIDir)
	creds, err := pki.LoadNodeCredentials(dir)
	switch {
	case err == nil:
		if a.cfg.EnrollToken == "" || !tokenChanged(dir, a.cfg.EnrollToken) {
			if !time.Now().Before(creds.Cert.NotAfter) {
				return nil, fmt.Errorf("node certificate expired at %s; create a new enrollment token in the dashboard and set enroll_token", creds.Cert.NotAfter.Format(time.RFC3339))
			}
			return creds, nil
		}
		a.log.Info("enrollment token changed; enrolling again (this creates a new node identity)")
	case errors.Is(err, fs.ErrNotExist):
		if a.cfg.EnrollToken == "" {
			return nil, errors.New("node is not enrolled: set enroll_token (or MODELBOX_NODE_ENROLL_TOKEN) to a token created in the dashboard")
		}
	default:
		return nil, fmt.Errorf("load credentials: %w", err)
	}

	backoff := time.Second
	for {
		creds, err := enroll(ctx, a)
		if err == nil {
			return creds, nil
		}
		if errors.Is(err, ErrEnrollRejected) || ctx.Err() != nil {
			return nil, err
		}
		a.log.Warn("enrollment failed; retrying", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(jitter(backoff)):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func tokenChanged(dir, token string) bool {
	t, err := pki.ParseEnrollToken(token)
	if err != nil {
		return false // Validate reports syntax errors
	}
	b, err := os.ReadFile(filepath.Join(dir, tokenHashFile))
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(b)) != t.Hash()
}

func enroll(ctx context.Context, a *Agent) (*pki.NodeCredentials, error) {
	tok, err := pki.ParseEnrollToken(a.cfg.EnrollToken)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEnrollRejected, err)
	}
	host, err := pki.HostFromURL(a.advertiseURL)
	if err != nil {
		return nil, fmt.Errorf("%w: advertise_url: %v", ErrEnrollRejected, err)
	}
	key, err := pki.NewKey()
	if err != nil {
		return nil, err
	}
	csr, err := pki.CreateCSR(key, []string{host})
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(a.cfg.Dashboard, grpc.WithTransportCredentials(credentials.NewTLS(pki.EnrollClientTLS(tok.CAFingerprint))))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	hostname, _ := os.Hostname()
	resp, err := modelboxv1.NewEnrollmentClient(conn).Enroll(cctx, &modelboxv1.EnrollRequest{
		Token: tok.String(), Csr: csr, AdvertiseUrl: a.advertiseURL, Hostname: hostname, AgentVersion: a.version,
	})
	if err != nil {
		switch status.Code(err) {
		case codes.Unauthenticated, codes.PermissionDenied, codes.InvalidArgument, codes.NotFound, codes.FailedPrecondition:
			return nil, fmt.Errorf("%w: %v", ErrEnrollRejected, err)
		}
		return nil, fmt.Errorf("enroll: %w", err)
	}
	creds, err := credentialsFromResponse(key, resp.GetNodeId(), resp.GetCertificate(), resp.GetCaCertificate(), tok.CAFingerprint)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEnrollRejected, err)
	}
	dir := filepath.Join(a.cfg.DataDir, PKIDir)
	if err := creds.Save(dir); err != nil {
		return nil, err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, tokenHashFile), []byte(tok.Hash()+"\n"), 0o600); err != nil {
		return nil, err
	}
	a.log.Info("enrolled", "node_id", creds.NodeID(), "expires", creds.Cert.NotAfter.Format(time.RFC3339))
	return creds, nil
}

// credentialsFromResponse validates an issued certificate: the CA matches
// the pinned fingerprint, the leaf is a node identity for nodeID, chains to
// the CA and carries our public key.
func credentialsFromResponse(key crypto.Signer, nodeID string, certDER, caDER []byte, caFingerprint string) (*pki.NodeCredentials, error) {
	if !pki.FingerprintsEqual(pki.Fingerprint(caDER), caFingerprint) {
		return nil, errors.New("dashboard returned a CA certificate that does not match the pinned fingerprint")
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, fmt.Errorf("parse CA certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("parse node certificate: %w", err)
	}
	if err := verifyNodeCert(leaf, ca, key, nodeID); err != nil {
		return nil, err
	}
	return &pki.NodeCredentials{Key: key, Cert: leaf, CA: ca}, nil
}

func verifyNodeCert(leaf, ca *x509.Certificate, key crypto.Signer, nodeID string) error {
	if !pki.ValidNodeID(nodeID) {
		return fmt.Errorf("invalid node id %q", nodeID)
	}
	if err := pki.CheckNodeCert(leaf, nodeID); err != nil {
		return err
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pki.PoolOf(ca), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return fmt.Errorf("node certificate does not chain to the CA: %w", err)
	}
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(key.Public()) {
		return errors.New("issued certificate does not match our key")
	}
	return nil
}
