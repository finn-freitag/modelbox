package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Common names and URI SANs of the modelbox identities.
const (
	// DashboardServerCN is the CN of the dashboard gRPC server certificate.
	DashboardServerCN = "modelbox-dashboard"
	// DashboardClientCN is the CN of the dashboard inference client
	// certificate presented to nodes.
	DashboardClientCN = "dashboard"

	dashboardServerURI = "urn:modelbox:dashboard"
	dashboardClientURI = "urn:modelbox:dashboard-client"
	nodeURIPrefix      = "urn:modelbox:node:"
)

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidNodeID reports whether id is a lowercase canonical UUID, the only
// accepted form of node ids.
func ValidNodeID(id string) bool { return uuidRe.MatchString(id) }

// NodeURI returns the URI SAN carried by the certificate of node nodeID.
func NodeURI(nodeID string) string { return nodeURIPrefix + nodeID }

// IssueServerCert issues a fresh dashboard gRPC server certificate
// (CN=modelbox-dashboard, EKU serverAuth, valid DashboardCertValidity) for
// hosts (DNS names or IP literals; "localhost", 127.0.0.1 and ::1 are always
// included). The returned chain contains the CA certificate because agents
// pin the CA by fingerprint during enrollment and must see it.
func (ca *CA) IssueServerCert(hosts []string) (tls.Certificate, error) {
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: DashboardServerCN, Organization: []string{"modelbox"}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		URIs:        []*url.URL{mustURL(dashboardServerURI)},
	}
	for _, h := range append([]string{"localhost", "127.0.0.1", "::1"}, hosts...) {
		addHost(tmpl, h)
	}
	return ca.issueKeyPair(tmpl, DashboardCertValidity)
}

// IssueDashboardClientCert issues the client certificate the dashboard
// presents to node inference servers (CN=dashboard, EKU clientAuth, valid
// DashboardCertValidity). The chain includes the CA certificate.
func (ca *CA) IssueDashboardClientCert() (tls.Certificate, error) {
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: DashboardClientCN, Organization: []string{"modelbox"}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:        []*url.URL{mustURL(dashboardClientURI)},
	}
	return ca.issueKeyPair(tmpl, DashboardCertValidity)
}

// SignNodeCSR validates a DER-encoded PKCS#10 CSR and issues a node
// certificate: CN = nodeID, URI SAN urn:modelbox:node:<nodeID>, EKU
// clientAuth+serverAuth, validity NodeCertValidity.
//
// Validation: signature must verify, the key must be ECDSA P-256, the CSR
// may only contain DNS and IP SANs (no URI/e-mail SANs) and every SAN must
// be one of allowedHosts (typically the host of the node's advertise URL;
// compared case-insensitively, IPs by value). The CSR subject is ignored.
func (ca *CA) SignNodeCSR(csrDER []byte, nodeID string, allowedHosts []string) (*x509.Certificate, error) {
	if !ValidNodeID(nodeID) {
		return nil, fmt.Errorf("pki: invalid node id %q", nodeID)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, fmt.Errorf("pki: parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("pki: CSR signature: %w", err)
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("pki: CSR key must be ECDSA P-256")
	}
	if len(csr.URIs) > 0 || len(csr.EmailAddresses) > 0 {
		return nil, errors.New("pki: CSR must not contain URI or e-mail SANs")
	}
	allowed := newHostSet(allowedHosts)
	for _, d := range csr.DNSNames {
		if !allowed.hasDNS(d) {
			return nil, fmt.Errorf("pki: CSR DNS SAN %q not allowed (allowed: %v)", d, allowedHosts)
		}
	}
	for _, ip := range csr.IPAddresses {
		if !allowed.hasIP(ip) {
			return nil, fmt.Errorf("pki: CSR IP SAN %s not allowed (allowed: %v)", ip, allowedHosts)
		}
	}
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: nodeID, Organization: []string{"modelbox nodes"}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		DNSNames:    csr.DNSNames,
		IPAddresses: csr.IPAddresses,
		URIs:        []*url.URL{mustURL(NodeURI(nodeID))},
	}
	return ca.sign(tmpl, pub, time.Now(), NodeCertValidity)
}

// CreateCSR creates a DER-encoded CSR for a node key. hosts (DNS names or IP
// literals) become SANs and must match what the dashboard allows (the host of
// the advertise URL). The subject is a placeholder; the dashboard assigns
// CN = node UUID.
func CreateCSR(key crypto.Signer, hosts []string) ([]byte, error) {
	tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: "modelbox-node"}}
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		return nil, fmt.Errorf("pki: create CSR: %w", err)
	}
	return der, nil
}

// HostFromURL returns the host (without port and brackets) of an advertise
// URL such as "https://10.0.0.5:7444"; it is what SignNodeCSR should be
// given as allowedHosts.
func HostFromURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("pki: parse URL: %w", err)
	}
	if u.Scheme != "https" || u.Hostname() == "" {
		return "", fmt.Errorf("pki: advertise URL %q must be https://host[:port]", raw)
	}
	return u.Hostname(), nil
}

// NeedsRenewal reports whether cert expires within NodeRenewBefore of now.
func NeedsRenewal(cert *x509.Certificate, now time.Time) bool {
	return now.Add(NodeRenewBefore).After(cert.NotAfter)
}

// SerialString formats a certificate serial number the way modelbox stores
// it (lowercase hex). Use it for revocation checks.
func SerialString(serial *big.Int) string { return serial.Text(16) }

func (ca *CA) issueKeyPair(tmpl *x509.Certificate, validity time.Duration) (tls.Certificate, error) {
	key, err := NewKey()
	if err != nil {
		return tls.Certificate{}, err
	}
	cert, err := ca.sign(tmpl, &key.PublicKey, time.Now(), validity)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw, ca.Cert.Raw}, PrivateKey: key, Leaf: cert}, nil
}

// sign fills serial, validity and key usage into tmpl and signs it.
func (ca *CA) sign(tmpl *x509.Certificate, pub crypto.PublicKey, now time.Time, validity time.Duration) (*x509.Certificate, error) {
	tmpl.SerialNumber = randSerial()
	tmpl.NotBefore = now.Add(-clockSkew)
	tmpl.NotAfter = now.Add(validity)
	if tmpl.NotAfter.After(ca.Cert.NotAfter) {
		tmpl.NotAfter = ca.Cert.NotAfter
	}
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	tmpl.BasicConstraintsValid = true
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, pub, ca.Key)
	if err != nil {
		return nil, fmt.Errorf("pki: sign certificate: %w", err)
	}
	return x509.ParseCertificate(der)
}

func addHost(tmpl *x509.Certificate, h string) {
	h = strings.TrimSpace(h)
	if h == "" {
		return
	}
	if ip := net.ParseIP(h); ip != nil {
		if !slices.ContainsFunc(tmpl.IPAddresses, ip.Equal) {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		}
		return
	}
	h = strings.ToLower(h)
	if !slices.Contains(tmpl.DNSNames, h) {
		tmpl.DNSNames = append(tmpl.DNSNames, h)
	}
}

type hostSet struct {
	dns []string
	ips []net.IP
}

func newHostSet(hosts []string) hostSet {
	var s hostSet
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if ip := net.ParseIP(h); ip != nil {
			s.ips = append(s.ips, ip)
		} else if h != "" {
			s.dns = append(s.dns, strings.ToLower(strings.TrimSuffix(h, ".")))
		}
	}
	return s
}

func (s hostSet) hasDNS(d string) bool {
	return slices.Contains(s.dns, strings.ToLower(strings.TrimSuffix(d, ".")))
}

func (s hostSet) hasIP(ip net.IP) bool { return slices.ContainsFunc(s.ips, ip.Equal) }

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
