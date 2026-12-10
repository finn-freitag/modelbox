package pki

import (
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/finn-freitag/modelbox/internal/fsutil"
)

// File names of node credentials inside the agent data dir.
const (
	NodeKeyFile  = "node-key.pem"
	NodeCertFile = "node.pem"
	NodeCAFile   = "ca.pem"
)

// EncodeCertPEM PEM-encodes a DER certificate.
func EncodeCertPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// EncodeKeyPEM PEM-encodes a private key as PKCS#8.
func EncodeKeyPEM(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("pki: marshal key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParseCertPEM parses the first CERTIFICATE block of PEM data.
func ParseCertPEM(data []byte) (*x509.Certificate, error) {
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return nil, errors.New("pki: no CERTIFICATE PEM block")
		}
		if b.Type == "CERTIFICATE" {
			return x509.ParseCertificate(b.Bytes)
		}
	}
}

// ParseKeyPEM parses a PKCS#8, SEC1 (EC) private key PEM block.
func ParseKeyPEM(data []byte) (crypto.Signer, error) {
	b, _ := pem.Decode(data)
	if b == nil {
		return nil, errors.New("pki: no private key PEM block")
	}
	var (
		k   any
		err error
	)
	switch b.Type {
	case "PRIVATE KEY":
		k, err = x509.ParsePKCS8PrivateKey(b.Bytes)
	case "EC PRIVATE KEY":
		k, err = x509.ParseECPrivateKey(b.Bytes)
	default:
		return nil, fmt.Errorf("pki: unsupported key PEM type %q", b.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("pki: parse key: %w", err)
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("pki: key is not a signer")
	}
	return s, nil
}

// NodeCredentials are the files a node agent keeps after enrollment.
type NodeCredentials struct {
	Key  crypto.Signer
	Cert *x509.Certificate
	CA   *x509.Certificate
}

// TLSCertificate returns the key pair as tls.Certificate (leaf + CA chain).
func (c *NodeCredentials) TLSCertificate() tls.Certificate {
	return tls.Certificate{Certificate: [][]byte{c.Cert.Raw, c.CA.Raw}, PrivateKey: c.Key, Leaf: c.Cert}
}

// NodeID returns the node UUID (certificate CN).
func (c *NodeCredentials) NodeID() string { return c.Cert.Subject.CommonName }

// Save writes node-key.pem, node.pem and ca.pem (all 0600) into dir
// (created 0700). Each file is replaced atomically; the certificate is
// written last so a crash leaves at worst a key without matching cert,
// which LoadNodeCredentials detects.
func (c *NodeCredentials) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pki: create %s: %w", dir, err)
	}
	keyPEM, err := EncodeKeyPEM(c.Key)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, NodeCAFile), EncodeCertPEM(c.CA.Raw), 0o600); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(dir, NodeKeyFile), keyPEM, 0o600); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(filepath.Join(dir, NodeCertFile), EncodeCertPEM(c.Cert.Raw), 0o600)
}

// LoadNodeCredentials reads credentials written by Save and checks that the
// key matches the certificate and the certificate was issued by the CA. It
// does not check expiry (an expired node must re-enroll; see NeedsRenewal).
// A missing directory or file yields an error wrapping fs.ErrNotExist.
func LoadNodeCredentials(dir string) (*NodeCredentials, error) {
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) }
	keyPEM, err := read(NodeKeyFile)
	if err != nil {
		return nil, err
	}
	certPEM, err := read(NodeCertFile)
	if err != nil {
		return nil, err
	}
	caPEM, err := read(NodeCAFile)
	if err != nil {
		return nil, err
	}
	key, err := ParseKeyPEM(keyPEM)
	if err != nil {
		return nil, err
	}
	cert, err := ParseCertPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("pki: node cert: %w", err)
	}
	ca, err := ParseCertPEM(caPEM)
	if err != nil {
		return nil, fmt.Errorf("pki: CA cert: %w", err)
	}
	if !publicKeysEqual(cert.PublicKey, key.Public()) {
		return nil, errors.New("pki: node key does not match node certificate")
	}
	if err := cert.CheckSignatureFrom(ca); err != nil {
		return nil, fmt.Errorf("pki: node certificate not issued by CA: %w", err)
	}
	return &NodeCredentials{Key: key, Cert: cert, CA: ca}, nil
}
