package pki

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// ErrNoClientCert is returned by NodeIdentityFromState when the peer did not
// present a client certificate (legitimate only for Enrollment.Enroll).
var ErrNoClientCert = errors.New("pki: no client certificate")

// CertStore holds a certificate that can be swapped at runtime (renewal,
// periodic re-issue) without rebuilding TLS configs. It is safe for
// concurrent use.
type CertStore struct {
	p atomic.Pointer[tls.Certificate]
}

// NewCertStore returns a store initialised with c.
func NewCertStore(c tls.Certificate) *CertStore {
	s := &CertStore{}
	s.Set(c)
	return s
}

// Set replaces the certificate. If c.Leaf is nil it is parsed from
// c.Certificate[0].
func (s *CertStore) Set(c tls.Certificate) {
	if c.Leaf == nil && len(c.Certificate) > 0 {
		if leaf, err := x509.ParseCertificate(c.Certificate[0]); err == nil {
			c.Leaf = leaf
		}
	}
	s.p.Store(&c)
}

// Get returns the current certificate (nil if never set).
func (s *CertStore) Get() *tls.Certificate { return s.p.Load() }

// GetCertificate implements tls.Config.GetCertificate.
func (s *CertStore) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c := s.p.Load(); c != nil {
		return c, nil
	}
	return nil, errors.New("pki: no certificate configured")
}

// GetClientCertificate implements tls.Config.GetClientCertificate.
func (s *CertStore) GetClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	if c := s.p.Load(); c != nil {
		return c, nil
	}
	return &tls.Certificate{}, nil // send no certificate
}

// NodeIdentity is the authenticated identity of a node peer.
type NodeIdentity struct {
	// NodeID is the node UUID (certificate CN).
	NodeID string
	// Serial is the certificate serial in SerialString form; compare it with
	// the stored current serial to enforce revocation.
	Serial string
	// NotAfter is the certificate expiry (for renewal decisions).
	NotAfter time.Time
	Cert     *x509.Certificate
}

// NodeIdentityFromState extracts the node identity from a server-side TLS
// connection state whose client chain was verified by crypto/tls (as with
// DashboardGRPCServerTLS). Use it in every Control RPC, e.g. with
// grpc peer.FromContext → credentials.TLSInfo.State. It returns
// ErrNoClientCert if no certificate was presented. Revocation (serial
// comparison) is the caller's job.
func NodeIdentityFromState(cs tls.ConnectionState) (NodeIdentity, error) {
	if len(cs.PeerCertificates) == 0 {
		return NodeIdentity{}, ErrNoClientCert
	}
	if len(cs.VerifiedChains) == 0 {
		return NodeIdentity{}, errors.New("pki: client certificate chain not verified")
	}
	leaf := cs.PeerCertificates[0]
	if err := CheckNodeCert(leaf, ""); err != nil {
		return NodeIdentity{}, err
	}
	return NodeIdentity{
		NodeID:   leaf.Subject.CommonName,
		Serial:   SerialString(leaf.SerialNumber),
		NotAfter: leaf.NotAfter,
		Cert:     leaf,
	}, nil
}

// CheckNodeCert checks that leaf carries a node identity (UUID CN, matching
// URI SAN, client+server EKU). If nodeID is non-empty the CN must equal it.
// It does not verify the chain.
func CheckNodeCert(leaf *x509.Certificate, nodeID string) error {
	cn := leaf.Subject.CommonName
	if !ValidNodeID(cn) {
		return fmt.Errorf("pki: certificate CN %q is not a node id", cn)
	}
	if nodeID != "" && cn != nodeID {
		return fmt.Errorf("pki: certificate is for node %s, expected %s", cn, nodeID)
	}
	if len(leaf.URIs) != 1 || leaf.URIs[0].String() != NodeURI(cn) {
		return errors.New("pki: node certificate URI SAN mismatch")
	}
	if !hasEKU(leaf, x509.ExtKeyUsageClientAuth) || !hasEKU(leaf, x509.ExtKeyUsageServerAuth) {
		return errors.New("pki: node certificate lacks client/server EKU")
	}
	return nil
}

// DashboardGRPCServerTLS builds the dashboard gRPC (:7443) server config.
//
// Client certificates are optional at the TLS layer
// (VerifyClientCertIfGiven) because Enrollment.Enroll is called before the
// node has one. A certificate that IS presented must chain to the CA, be
// unexpired and carry a node identity, otherwise the handshake fails. Each
// Control RPC must additionally call NodeIdentityFromState and reject
// ErrNoClientCert and revoked serials.
func DashboardGRPCServerTLS(ca *x509.Certificate, server *CertStore) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: server.GetCertificate,
		ClientAuth:     tls.VerifyClientCertIfGiven,
		ClientCAs:      PoolOf(ca),
		NextProtos:     []string{"h2"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return nil
			}
			return CheckNodeCert(cs.PeerCertificates[0], "")
		},
	}
}

// NodeInferenceServerTLS builds the node inference (:7444) server config:
// a client certificate is required, must chain to the CA and must be the
// dashboard inference identity (CN=dashboard). node holds the node's own
// certificate and can be swapped on renewal. Callers using net/http should
// keep NextProtos ("h2", "http/1.1") as set.
func NodeInferenceServerTLS(ca *x509.Certificate, node *CertStore) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: node.GetCertificate,
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      PoolOf(ca),
		NextProtos:     []string{"h2", "http/1.1"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return ErrNoClientCert
			}
			return checkDashboardClientCert(cs.PeerCertificates[0])
		},
	}
}

// NodeClientTLS builds the dashboard → node inference client config. The
// server chain is verified against ca (expiry included) and the leaf must be
// the certificate of node nodeID. Host names are deliberately not checked:
// the node is identified by UUID, so advertise address changes do not break
// TLS. extra, if non-nil, is called with the verified leaf (use it for the
// revocation check against the node's current serial). client presents the
// CN=dashboard certificate. Callers using http.Transport must set
// ForceAttemptHTTP2.
func NodeClientTLS(ca *x509.Certificate, client *CertStore, nodeID string, extra func(leaf *x509.Certificate) error) *tls.Config {
	pool := PoolOf(ca)
	return &tls.Config{
		MinVersion:           tls.VersionTLS13,
		InsecureSkipVerify:   true, // replaced by VerifyConnection below
		GetClientCertificate: client.GetClientCertificate,
		NextProtos:           []string{"h2", "http/1.1"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			leaf, err := verifyServerChain(cs, pool)
			if err != nil {
				return err
			}
			if err := CheckNodeCert(leaf, nodeID); err != nil {
				return err
			}
			if extra != nil {
				return extra(leaf)
			}
			return nil
		},
	}
}

// ControlClientTLS builds the agent → dashboard config for Control.Connect:
// the server chain must verify against the stored CA and the leaf must be
// the dashboard server identity; client presents the node certificate.
func ControlClientTLS(ca *x509.Certificate, client *CertStore) *tls.Config {
	pool := PoolOf(ca)
	return &tls.Config{
		MinVersion:           tls.VersionTLS13,
		InsecureSkipVerify:   true, // replaced by VerifyConnection below
		GetClientCertificate: client.GetClientCertificate,
		NextProtos:           []string{"h2"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			leaf, err := verifyServerChain(cs, pool)
			if err != nil {
				return err
			}
			return checkDashboardServerCert(leaf)
		},
	}
}

// EnrollClientTLS builds the agent → dashboard config for
// Enrollment.Enroll. The agent has no CA yet: the server must send the CA
// certificate in its chain, the CA's fingerprint must equal caFingerprint
// (from the enrollment token), the leaf must verify against that CA and be
// the dashboard server identity. No client certificate is sent.
func EnrollClientTLS(caFingerprint string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by VerifyConnection below
		NextProtos:         []string{"h2"},
		VerifyConnection: func(cs tls.ConnectionState) error {
			var ca *x509.Certificate
			for _, c := range cs.PeerCertificates {
				if FingerprintsEqual(Fingerprint(c.Raw), caFingerprint) {
					ca = c
					break
				}
			}
			if ca == nil || !ca.IsCA {
				return errors.New("pki: dashboard CA fingerprint mismatch")
			}
			leaf, err := verifyServerChain(cs, PoolOf(ca))
			if err != nil {
				return err
			}
			return checkDashboardServerCert(leaf)
		},
	}
}

// verifyServerChain verifies the peer leaf against roots for serverAuth.
func verifyServerChain(cs tls.ConnectionState, roots *x509.CertPool) (*x509.Certificate, error) {
	if len(cs.PeerCertificates) == 0 {
		return nil, errors.New("pki: no server certificate")
	}
	leaf := cs.PeerCertificates[0]
	_, err := leaf.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if err != nil {
		return nil, fmt.Errorf("pki: verify server certificate: %w", err)
	}
	return leaf, nil
}

func checkDashboardServerCert(leaf *x509.Certificate) error {
	if leaf.Subject.CommonName != DashboardServerCN || len(leaf.URIs) != 1 || leaf.URIs[0].String() != dashboardServerURI {
		return fmt.Errorf("pki: server certificate %q is not the dashboard", leaf.Subject.CommonName)
	}
	return nil
}

func checkDashboardClientCert(leaf *x509.Certificate) error {
	if leaf.Subject.CommonName != DashboardClientCN || len(leaf.URIs) != 1 || leaf.URIs[0].String() != dashboardClientURI {
		return fmt.Errorf("pki: client certificate %q is not the dashboard", leaf.Subject.CommonName)
	}
	if !hasEKU(leaf, x509.ExtKeyUsageClientAuth) {
		return errors.New("pki: dashboard certificate lacks clientAuth EKU")
	}
	return nil
}

func hasEKU(c *x509.Certificate, want x509.ExtKeyUsage) bool {
	for _, u := range c.ExtKeyUsage {
		if u == want {
			return true
		}
	}
	return false
}
