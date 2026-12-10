// Package pki implements the modelbox certificate authority and everything
// built on it: the CA itself, dashboard server/client certificates, node
// certificate signing from CSRs, enrollment tokens, peer identity checks and
// the TLS configurations of every modelbox connection.
//
// Identities (all certificates are signed by the single modelbox CA):
//
//	dashboard gRPC server   CN=modelbox-dashboard  URI urn:modelbox:dashboard         EKU serverAuth
//	dashboard inference     CN=dashboard           URI urn:modelbox:dashboard-client  EKU clientAuth
//	node                    CN=<node UUID>         URI urn:modelbox:node:<UUID>        EKU clientAuth+serverAuth
//
// Peers are identified by CN and URI SAN together; host names are not used
// for identity (node certificates carry the advertised host only so that
// generic TLS clients can talk to them). The package depends only on the
// standard library.
package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/finn-freitag/modelbox/internal/fsutil"
)

// File names inside a CA directory.
const (
	CACertFile = "ca.pem"
	CAKeyFile  = "ca-key.pem"
)

// Validity periods and renewal threshold.
const (
	CAValidity            = 10 * 365 * 24 * time.Hour
	NodeCertValidity      = 90 * 24 * time.Hour
	NodeRenewBefore       = 30 * 24 * time.Hour
	DashboardCertValidity = 365 * 24 * time.Hour
	// clockSkew backdates NotBefore to tolerate unsynchronised clocks.
	clockSkew = time.Hour
)

// CA is the modelbox certificate authority (ECDSA P-256).
type CA struct {
	Cert *x509.Certificate
	Key  crypto.Signer
}

// LoadOrCreateCA loads the CA from dir (ca.pem, ca-key.pem) or, if neither
// file exists, creates a new CA there. The directory is created with mode
// 0700 and both files are written with mode 0600. If only one of the two
// files exists an error is returned instead of silently replacing the CA.
func LoadOrCreateCA(dir string) (*CA, error) {
	certPath, keyPath := filepath.Join(dir, CACertFile), filepath.Join(dir, CAKeyFile)
	_, certErr := os.Stat(certPath)
	_, keyErr := os.Stat(keyPath)
	switch {
	case certErr == nil && keyErr == nil:
		return LoadCA(dir)
	case errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist):
		ca, err := NewCA()
		if err != nil {
			return nil, err
		}
		if err := ca.Save(dir); err != nil {
			return nil, err
		}
		return ca, nil
	case certErr != nil && !errors.Is(certErr, fs.ErrNotExist):
		return nil, fmt.Errorf("pki: stat CA cert: %w", certErr)
	case keyErr != nil && !errors.Is(keyErr, fs.ErrNotExist):
		return nil, fmt.Errorf("pki: stat CA key: %w", keyErr)
	default:
		return nil, fmt.Errorf("pki: incomplete CA in %s: need both %s and %s", dir, CACertFile, CAKeyFile)
	}
}

// LoadCA loads an existing CA from dir and checks that key and certificate
// belong together and that the certificate is a CA.
func LoadCA(dir string) (*CA, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, CACertFile))
	if err != nil {
		return nil, fmt.Errorf("pki: read CA cert: %w", err)
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, CAKeyFile))
	if err != nil {
		return nil, fmt.Errorf("pki: read CA key: %w", err)
	}
	cert, err := ParseCertPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("pki: CA cert: %w", err)
	}
	key, err := ParseKeyPEM(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("pki: CA key: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("pki: CA certificate is not a CA")
	}
	if !publicKeysEqual(cert.PublicKey, key.Public()) {
		return nil, errors.New("pki: CA key does not match CA certificate")
	}
	return &CA{Cert: cert, Key: key}, nil
}

// NewCA creates a new in-memory CA valid for CAValidity.
func NewCA() (*CA, error) {
	key, err := NewKey()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          randSerial(),
		Subject:               pkix.Name{CommonName: "modelbox CA", Organization: []string{"modelbox"}},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.Add(CAValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("pki: create CA: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{Cert: cert, Key: key}, nil
}

// Save writes the CA to dir (created with 0700) as ca.pem and ca-key.pem,
// both 0600, using atomic replace.
func (ca *CA) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pki: create CA dir: %w", err)
	}
	keyPEM, err := EncodeKeyPEM(ca.Key)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, CAKeyFile), keyPEM, 0o600); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(filepath.Join(dir, CACertFile), EncodeCertPEM(ca.Cert.Raw), 0o600)
}

// Fingerprint returns the CA fingerprint as used in enrollment tokens
// (unpadded base64url of sha256 over the certificate DER).
func (ca *CA) Fingerprint() string { return Fingerprint(ca.Cert.Raw) }

// Pool returns a new certificate pool containing only the CA certificate.
func (ca *CA) Pool() *x509.CertPool { return PoolOf(ca.Cert) }

// PoolOf returns a new certificate pool containing only c.
func PoolOf(c *x509.Certificate) *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(c)
	return p
}

// NewKey generates an ECDSA P-256 private key.
func NewKey() (*ecdsa.PrivateKey, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("pki: generate key: %w", err)
	}
	return k, nil
}

// randSerial returns a random positive 127-bit serial number.
func randSerial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(fmt.Sprintf("pki: crypto/rand failed: %v", err))
	}
	return n.Add(n, big.NewInt(1))
}

func publicKeysEqual(a, b crypto.PublicKey) bool {
	type equaler interface{ Equal(crypto.PublicKey) bool }
	ea, ok := a.(equaler)
	return ok && ea.Equal(b)
}
