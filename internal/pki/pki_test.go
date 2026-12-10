package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testNodeID = "0b6f3c2e-8d1a-4c7b-9e2f-1a2b3c4d5e6f"

func mustCA(t *testing.T) *CA {
	t.Helper()
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// issueNode creates a node key, CSR and certificate signed by ca.
func issueNode(t *testing.T, ca *CA, nodeID string) *NodeCredentials {
	t.Helper()
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := CreateCSR(key, []string{"10.0.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignNodeCSR(csr, nodeID, []string{"10.0.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	return &NodeCredentials{Key: key, Cert: cert, CA: ca.Cert}
}

func TestLoadOrCreateCA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pki")
	ca1, err := LoadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{CACertFile, CAKeyFile} {
		st, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, want 0600", f, st.Mode().Perm())
		}
	}
	st, _ := os.Stat(dir)
	if st.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", st.Mode().Perm())
	}
	ca2, err := LoadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !ca1.Cert.Equal(ca2.Cert) || ca1.Fingerprint() != ca2.Fingerprint() {
		t.Fatal("reloaded CA differs")
	}
	if !ca2.Cert.IsCA || ca2.Cert.PublicKeyAlgorithm != x509.ECDSA {
		t.Fatal("unexpected CA properties")
	}
	if d := ca2.Cert.NotAfter.Sub(ca2.Cert.NotBefore); d < CAValidity {
		t.Errorf("CA validity %v < %v", d, CAValidity)
	}
}

func TestLoadOrCreateCAIncomplete(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, CACertFile), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(dir); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("want incomplete CA error, got %v", err)
	}
}

func TestLoadCAKeyMismatch(t *testing.T) {
	dir := t.TempDir()
	a, b := mustCA(t), mustCA(t)
	if err := a.Save(dir); err != nil {
		t.Fatal(err)
	}
	kb, _ := EncodeKeyPEM(b.Key)
	if err := os.WriteFile(filepath.Join(dir, CAKeyFile), kb, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCA(dir); err == nil {
		t.Fatal("expected key mismatch error")
	}
}

func TestEnrollToken(t *testing.T) {
	ca := mustCA(t)
	tok, err := NewEnrollToken(ca.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	s := tok.String()
	if !strings.HasPrefix(s, "mbx1.") {
		t.Fatalf("token %q lacks prefix", s)
	}
	got, err := ParseEnrollToken("  " + s + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if got != tok {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", got, tok)
	}
	if got.Hash() != TokenHash(tok.Secret) || len(got.Hash()) != 64 {
		t.Fatal("hash mismatch")
	}
	tok2, _ := NewEnrollToken(ca.Fingerprint())
	if tok2.Secret == tok.Secret {
		t.Fatal("secrets not random")
	}

	bad := []string{
		"",
		"mbx1",
		"mbx2." + tok.CAFingerprint + "." + tok.Secret,
		"mbx1." + tok.CAFingerprint,
		"mbx1.abc." + tok.Secret,
		"mbx1." + tok.CAFingerprint + ".short",
		"mbx1." + tok.CAFingerprint + "." + tok.Secret + "x",
		"mbx1." + tok.CAFingerprint + "." + tok.Secret + ".extra",
		"mbx1." + tok.CAFingerprint + "=." + tok.Secret,
	}
	for _, b := range bad {
		if _, err := ParseEnrollToken(b); err == nil {
			t.Errorf("ParseEnrollToken(%q) succeeded", b)
		}
	}
	if _, err := NewEnrollToken("nope"); err == nil {
		t.Error("NewEnrollToken accepted bad fingerprint")
	}
}

func TestFingerprints(t *testing.T) {
	ca := mustCA(t)
	if len(ca.Fingerprint()) != 43 {
		t.Errorf("fingerprint length %d", len(ca.Fingerprint()))
	}
	h := FingerprintHex(ca.Cert.Raw)
	if len(h) != 32*3-1 || strings.Count(h, ":") != 31 {
		t.Errorf("bad hex fingerprint %q", h)
	}
	if !FingerprintsEqual(ca.Fingerprint(), Fingerprint(ca.Cert.Raw)) || FingerprintsEqual(ca.Fingerprint(), "x") {
		t.Error("FingerprintsEqual wrong")
	}
}

func TestSignNodeCSR(t *testing.T) {
	ca := mustCA(t)
	creds := issueNode(t, ca, testNodeID)
	c := creds.Cert
	if c.Subject.CommonName != testNodeID {
		t.Errorf("CN = %q", c.Subject.CommonName)
	}
	if err := CheckNodeCert(c, testNodeID); err != nil {
		t.Error(err)
	}
	if d := c.NotAfter.Sub(time.Now()); d < NodeCertValidity-time.Minute || d > NodeCertValidity {
		t.Errorf("validity remaining %v", d)
	}
	if len(c.IPAddresses) != 1 || !c.IPAddresses[0].Equal(net.ParseIP("10.0.0.5")) {
		t.Errorf("IP SANs = %v", c.IPAddresses)
	}
	if _, err := c.Verify(x509.VerifyOptions{Roots: ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("verify: %v", err)
	}
	if NeedsRenewal(c, time.Now()) {
		t.Error("fresh cert needs renewal")
	}
	if !NeedsRenewal(c, time.Now().Add(61*24*time.Hour)) {
		t.Error("cert with <30d left does not need renewal")
	}
}

func TestSignNodeCSRRejects(t *testing.T) {
	ca := mustCA(t)
	key, _ := NewKey()
	csrFor := func(hosts ...string) []byte {
		b, err := CreateCSR(key, hosts)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	csr384, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, p384)
	uriCSR, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		URIs: []*url.URL{mustURL(NodeURI(testNodeID))},
	}, key)
	tampered := csrFor("10.0.0.5")
	tampered = append([]byte(nil), tampered...)
	tampered[len(tampered)-3] ^= 0xff

	tests := []struct {
		name    string
		csr     []byte
		nodeID  string
		allowed []string
	}{
		{"bad node id", csrFor(), "NODE", nil},
		{"uppercase uuid", csrFor(), strings.ToUpper(testNodeID), nil},
		{"garbage", []byte("nope"), testNodeID, nil},
		{"tampered signature", tampered, testNodeID, []string{"10.0.0.5"}},
		{"p384 key", csr384, testNodeID, nil},
		{"uri san", uriCSR, testNodeID, nil},
		{"ip not allowed", csrFor("10.0.0.6"), testNodeID, []string{"10.0.0.5"}},
		{"dns not allowed", csrFor("dashboard.example.com"), testNodeID, []string{"node1.example.com"}},
		{"nothing allowed", csrFor("node1.example.com"), testNodeID, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ca.SignNodeCSR(tt.csr, tt.nodeID, tt.allowed); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	// Case-insensitive DNS match and no-SAN CSR are fine.
	if _, err := ca.SignNodeCSR(csrFor("Node1.Example.com"), testNodeID, []string{"node1.example.com"}); err != nil {
		t.Errorf("case-insensitive DNS: %v", err)
	}
	if _, err := ca.SignNodeCSR(csrFor(), testNodeID, nil); err != nil {
		t.Errorf("no SAN: %v", err)
	}
}

func TestHostFromURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://10.0.0.5:7444":    "10.0.0.5",
		"https://[fd00::1]:7444":   "fd00::1",
		"https://node.example.com": "node.example.com",
	} {
		got, err := HostFromURL(in)
		if err != nil || got != want {
			t.Errorf("HostFromURL(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"http://10.0.0.5:7444", "10.0.0.5:7444", "https://"} {
		if _, err := HostFromURL(in); err == nil {
			t.Errorf("HostFromURL(%q) succeeded", in)
		}
	}
}

func TestNodeCredentialsSaveLoad(t *testing.T) {
	ca := mustCA(t)
	creds := issueNode(t, ca, testNodeID)
	dir := filepath.Join(t.TempDir(), "data")
	if _, err := LoadNodeCredentials(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want ErrNotExist, got %v", err)
	}
	if err := creds.Save(dir); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{NodeKeyFile, NodeCertFile, NodeCAFile} {
		st, err := os.Stat(filepath.Join(dir, f))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, err, st)
		}
	}
	got, err := LoadNodeCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.NodeID() != testNodeID || !got.Cert.Equal(creds.Cert) || !got.CA.Equal(ca.Cert) {
		t.Fatal("loaded credentials differ")
	}
	// A key that does not match the certificate is rejected.
	other, _ := NewKey()
	kb, _ := EncodeKeyPEM(other)
	if err := os.WriteFile(filepath.Join(dir, NodeKeyFile), kb, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNodeCredentials(dir); err == nil {
		t.Fatal("mismatched key accepted")
	}
}

func TestCertStore(t *testing.T) {
	ca := mustCA(t)
	c1, _ := ca.IssueDashboardClientCert()
	c1.Leaf = nil
	s := NewCertStore(c1)
	if s.Get().Leaf == nil {
		t.Fatal("leaf not parsed")
	}
	c2, _ := ca.IssueDashboardClientCert()
	s.Set(c2)
	got, err := s.GetCertificate(nil)
	if err != nil || !got.Leaf.Equal(c2.Leaf) {
		t.Fatal("Set did not replace certificate")
	}
	var empty CertStore
	if _, err := empty.GetCertificate(nil); err == nil {
		t.Fatal("empty store returned certificate")
	}
	if c, err := empty.GetClientCertificate(nil); err != nil || len(c.Certificate) != 0 {
		t.Fatal("empty store should send no client certificate")
	}
}

// --- TLS handshake tests ---------------------------------------------------

type handshakeResult struct {
	clientErr, serverErr error
	server               tls.ConnectionState
}

func handshake(t *testing.T, client, server *tls.Config) handshakeResult {
	t.Helper()
	// Loopback TCP (not net.Pipe): its buffering lets a failing side send
	// its alert without the peer actively reading.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type srvResult struct {
		err   error
		state tls.ConnectionState
	}
	done := make(chan srvResult, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- srvResult{err: err}
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		srv := tls.Server(c, server)
		err = srv.Handshake()
		if err == nil {
			// TLS 1.3: read the client's byte so a late client-side
			// rejection surfaces here too.
			_, err = srv.Read(make([]byte, 1))
		}
		done <- srvResult{err: err, state: srv.ConnectionState()}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	cli := tls.Client(conn, client)
	var r handshakeResult
	r.clientErr = cli.Handshake()
	if r.clientErr == nil {
		_, _ = cli.Write([]byte{1})
	} else {
		conn.Close()
	}
	sr := <-done
	r.serverErr, r.server = sr.err, sr.state
	return r
}

func ok(r handshakeResult) bool { return r.clientErr == nil && r.serverErr == nil }

// expiredNode issues a node cert that expired an hour ago.
func expiredNode(t *testing.T, ca *CA, nodeID string) tls.Certificate {
	t.Helper()
	key, _ := NewKey()
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: nodeID},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		URIs:        []*url.URL{mustURL(NodeURI(nodeID))},
	}
	cert, err := ca.sign(tmpl, &key.PublicKey, time.Now().Add(-NodeCertValidity-time.Hour), NodeCertValidity)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw, ca.Cert.Raw}, PrivateKey: key, Leaf: cert}
}

func TestEnrollAndControlTLS(t *testing.T) {
	ca, other := mustCA(t), mustCA(t)
	srvCert, err := ca.IssueServerCert([]string{"dash.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	server := DashboardGRPCServerTLS(ca.Cert, NewCertStore(srvCert))

	t.Run("enroll pinned fingerprint", func(t *testing.T) {
		r := handshake(t, EnrollClientTLS(ca.Fingerprint()), server)
		if !ok(r) {
			t.Fatalf("handshake: client=%v server=%v", r.clientErr, r.serverErr)
		}
		if _, err := NodeIdentityFromState(r.server); !errors.Is(err, ErrNoClientCert) {
			t.Fatalf("want ErrNoClientCert, got %v", err)
		}
	})
	t.Run("enroll wrong fingerprint", func(t *testing.T) {
		if r := handshake(t, EnrollClientTLS(other.Fingerprint()), server); r.clientErr == nil {
			t.Fatal("client accepted wrong CA")
		}
	})
	t.Run("enroll server signed by other CA with pinned CA in chain", func(t *testing.T) {
		// Attacker serves a leaf from its own CA but appends our CA cert.
		forged, _ := other.IssueServerCert(nil)
		forged.Certificate = [][]byte{forged.Certificate[0], ca.Cert.Raw}
		srv := DashboardGRPCServerTLS(ca.Cert, NewCertStore(forged))
		if r := handshake(t, EnrollClientTLS(ca.Fingerprint()), srv); r.clientErr == nil {
			t.Fatal("client accepted forged leaf")
		}
	})
	t.Run("enroll server is a node cert", func(t *testing.T) {
		n := issueNode(t, ca, testNodeID).TLSCertificate()
		srv := DashboardGRPCServerTLS(ca.Cert, NewCertStore(n))
		if r := handshake(t, EnrollClientTLS(ca.Fingerprint()), srv); r.clientErr == nil {
			t.Fatal("client accepted node cert as dashboard")
		}
	})
	t.Run("control with node cert", func(t *testing.T) {
		n := issueNode(t, ca, testNodeID)
		r := handshake(t, ControlClientTLS(ca.Cert, NewCertStore(n.TLSCertificate())), server)
		if !ok(r) {
			t.Fatalf("handshake: client=%v server=%v", r.clientErr, r.serverErr)
		}
		id, err := NodeIdentityFromState(r.server)
		if err != nil {
			t.Fatal(err)
		}
		if id.NodeID != testNodeID || id.Serial != SerialString(n.Cert.SerialNumber) {
			t.Fatalf("identity = %+v", id)
		}
	})
	t.Run("control with cert from other CA", func(t *testing.T) {
		n := issueNode(t, other, testNodeID)
		if r := handshake(t, ControlClientTLS(ca.Cert, NewCertStore(n.TLSCertificate())), server); ok(r) {
			t.Fatal("server accepted foreign client cert")
		}
	})
	t.Run("control with expired node cert", func(t *testing.T) {
		if r := handshake(t, ControlClientTLS(ca.Cert, NewCertStore(expiredNode(t, ca, testNodeID))), server); ok(r) {
			t.Fatal("server accepted expired client cert")
		}
	})
	t.Run("control with dashboard client cert", func(t *testing.T) {
		d, _ := ca.IssueDashboardClientCert()
		if r := handshake(t, ControlClientTLS(ca.Cert, NewCertStore(d)), server); ok(r) {
			t.Fatal("server accepted non-node identity")
		}
	})
	t.Run("control against other CA dashboard", func(t *testing.T) {
		otherSrv, _ := other.IssueServerCert(nil)
		srv := DashboardGRPCServerTLS(other.Cert, NewCertStore(otherSrv))
		n := issueNode(t, ca, testNodeID)
		if r := handshake(t, ControlClientTLS(ca.Cert, NewCertStore(n.TLSCertificate())), srv); r.clientErr == nil {
			t.Fatal("agent accepted dashboard of other CA")
		}
	})
}

func TestInferenceTLS(t *testing.T) {
	ca, other := mustCA(t), mustCA(t)
	node := issueNode(t, ca, testNodeID)
	server := NodeInferenceServerTLS(ca.Cert, NewCertStore(node.TLSCertificate()))
	dash, _ := ca.IssueDashboardClientCert()
	dashStore := NewCertStore(dash)

	t.Run("ok", func(t *testing.T) {
		r := handshake(t, NodeClientTLS(ca.Cert, dashStore, testNodeID, nil), server)
		if !ok(r) {
			t.Fatalf("handshake: client=%v server=%v", r.clientErr, r.serverErr)
		}
	})
	t.Run("extra check rejects", func(t *testing.T) {
		revoked := func(*x509.Certificate) error { return errors.New("revoked") }
		if r := handshake(t, NodeClientTLS(ca.Cert, dashStore, testNodeID, revoked), server); r.clientErr == nil {
			t.Fatal("extra check ignored")
		}
	})
	t.Run("wrong node id", func(t *testing.T) {
		if r := handshake(t, NodeClientTLS(ca.Cert, dashStore, "11111111-2222-3333-4444-555555555555", nil), server); r.clientErr == nil {
			t.Fatal("client accepted wrong node")
		}
	})
	t.Run("node cert from other CA", func(t *testing.T) {
		n := issueNode(t, other, testNodeID)
		srv := NodeInferenceServerTLS(ca.Cert, NewCertStore(n.TLSCertificate()))
		if r := handshake(t, NodeClientTLS(ca.Cert, dashStore, testNodeID, nil), srv); r.clientErr == nil {
			t.Fatal("client accepted foreign node cert")
		}
	})
	t.Run("expired node cert", func(t *testing.T) {
		srv := NodeInferenceServerTLS(ca.Cert, NewCertStore(expiredNode(t, ca, testNodeID)))
		if r := handshake(t, NodeClientTLS(ca.Cert, dashStore, testNodeID, nil), srv); r.clientErr == nil {
			t.Fatal("client accepted expired node cert")
		}
	})
	t.Run("client is another node (wrong CN)", func(t *testing.T) {
		n2 := issueNode(t, ca, "11111111-2222-3333-4444-555555555555")
		if r := handshake(t, NodeClientTLS(ca.Cert, NewCertStore(n2.TLSCertificate()), testNodeID, nil), server); ok(r) {
			t.Fatal("node accepted another node as dashboard")
		}
	})
	t.Run("client without cert", func(t *testing.T) {
		if r := handshake(t, NodeClientTLS(ca.Cert, &CertStore{}, testNodeID, nil), server); ok(r) {
			t.Fatal("node accepted client without certificate")
		}
	})
	t.Run("dashboard cert from other CA", func(t *testing.T) {
		od, _ := other.IssueDashboardClientCert()
		if r := handshake(t, NodeClientTLS(ca.Cert, NewCertStore(od), testNodeID, nil), server); ok(r) {
			t.Fatal("node accepted dashboard cert of other CA")
		}
	})
}

func TestIssueServerCertHosts(t *testing.T) {
	ca := mustCA(t)
	c, err := ca.IssueServerCert([]string{"Dash.Example.com", "192.0.2.1", "", "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Leaf.VerifyHostname("dash.example.com"); err != nil {
		t.Error(err)
	}
	if err := c.Leaf.VerifyHostname("192.0.2.1"); err != nil {
		t.Error(err)
	}
	if len(c.Leaf.DNSNames) != 2 {
		t.Errorf("DNS SANs not deduplicated: %v", c.Leaf.DNSNames)
	}
	if len(c.Certificate) != 2 {
		t.Error("chain must include CA")
	}
}
