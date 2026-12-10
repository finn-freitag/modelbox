package node

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

const testNodeID = "0b6e7c2a-1d2f-4c3b-9a8e-123456789abc"

type fakeDashboard struct {
	modelboxv1.UnimplementedEnrollmentServer
	modelboxv1.UnimplementedControlServer
	ca    *pki.CA
	token pki.EnrollToken
	used  bool

	hello  chan *modelboxv1.Hello
	in     chan *modelboxv1.AgentMessage
	out    chan *modelboxv1.DashboardMessage
	peerID chan string
}

func (f *fakeDashboard) Enroll(ctx context.Context, req *modelboxv1.EnrollRequest) (*modelboxv1.EnrollResponse, error) {
	t, err := pki.ParseEnrollToken(req.GetToken())
	if err != nil || t.Hash() != f.token.Hash() || f.used {
		return nil, status.Error(codes.PermissionDenied, "invalid token")
	}
	f.used = true
	host, err := pki.HostFromURL(req.GetAdvertiseUrl())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	cert, err := f.ca.SignNodeCSR(req.GetCsr(), testNodeID, []string{host})
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &modelboxv1.EnrollResponse{NodeId: testNodeID, Certificate: cert.Raw, CaCertificate: f.ca.Cert.Raw}, nil
}

func (f *fakeDashboard) Connect(stream modelboxv1.Control_ConnectServer) error {
	p, _ := peer.FromContext(stream.Context())
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return status.Error(codes.Unauthenticated, "no tls")
	}
	id, err := pki.NodeIdentityFromState(ti.State)
	if err != nil {
		return status.Error(codes.Unauthenticated, err.Error())
	}
	f.peerID <- id.NodeID
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	f.hello <- first.GetHello()
	errc := make(chan error, 1)
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				errc <- err
				return
			}
			f.in <- m
		}
	}()
	for {
		select {
		case m := <-f.out:
			if err := stream.Send(m); err != nil {
				return err
			}
		case err := <-errc:
			return err
		}
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// next waits for an agent message matching pred.
func (f *fakeDashboard) next(t *testing.T, pred func(*modelboxv1.AgentMessage) bool) *modelboxv1.AgentMessage {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case m := <-f.in:
			if pred(m) {
				return m
			}
		case <-deadline:
			t.Fatal("timeout waiting for agent message")
		}
	}
}

func statusIs(id string, phase modelboxv1.DeploymentPhase) func(*modelboxv1.AgentMessage) bool {
	return func(m *modelboxv1.AgentMessage) bool {
		st := m.GetDeploymentStatus()
		return st != nil && st.GetDeploymentId() == id && st.GetPhase() == phase
	}
}

func TestAgentEndToEnd(t *testing.T) {
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := ca.IssueServerCert([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := pki.NewEnrollToken(ca.Fingerprint())
	dash := &fakeDashboard{ca: ca, token: tok, hello: make(chan *modelboxv1.Hello, 1),
		in: make(chan *modelboxv1.AgentMessage, 64), out: make(chan *modelboxv1.DashboardMessage, 8), peerID: make(chan string, 4)}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(pki.DashboardGRPCServerTLS(ca.Cert, pki.NewCertStore(serverCert)))))
	modelboxv1.RegisterEnrollmentServer(gs, dash)
	modelboxv1.RegisterControlServer(gs, dash)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go gs.Serve(ln)
	defer gs.Stop()

	// Fake driver backend.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "echo %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
	}))
	defer backend.Close()

	listen, health := freeAddr(t), freeAddr(t)
	dataDir := t.TempDir()
	yml := fmt.Sprintf(`dashboard: %s
enroll_token: %s
data_dir: %s
listen: %s
advertise_url: https://%s
health_listen: %s
drivers:
  fake: { url: %s }
`, ln.Addr(), tok, dataDir, listen, listen, health, backend.URL)
	cfg, err := ParseConfig([]byte(yml))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	agent, err := New(cfg, log, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	select {
	case id := <-dash.peerID:
		if id != testNodeID {
			t.Fatalf("peer id %s", id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("agent did not connect")
	}
	hello := <-dash.hello
	if hello.GetNodeId() != testNodeID || hello.GetAdvertiseUrl() != "https://"+listen || hello.GetHardware().GetCpuCores() == 0 ||
		len(hello.GetDrivers()) != 1 || !hello.GetDrivers()[0].GetHealthy() {
		t.Fatalf("hello = %v", hello)
	}
	for _, f := range []string{pki.NodeKeyFile, pki.NodeCertFile, pki.NodeCAFile} {
		fi, err := os.Stat(filepath.Join(dataDir, PKIDir, f))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, err, fi)
		}
	}

	dash.out <- &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Welcome{Welcome: &modelboxv1.Welcome{
		NodeId: testNodeID, Revision: 1, Deployments: []*modelboxv1.Deployment{fakeDep("dep-1", "e2e-model", 1, 0)}}}}
	dash.next(t, statusIs("dep-1", phaseReady))

	dash.out <- &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Ping{Ping: &modelboxv1.Ping{Nonce: 77}}}
	dash.next(t, func(m *modelboxv1.AgentMessage) bool { return m.GetPong().GetNonce() == 77 })

	// Inference over mTLS with the dashboard client identity.
	clientCert, err := ca.IssueDashboardClientCert()
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{TLSClientConfig: pki.NodeClientTLS(ca.Cert, pki.NewCertStore(clientCert), testNodeID, nil), ForceAttemptHTTP2: true}
	hc := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	req, _ := http.NewRequest("POST", "https://"+listen+"/d/fake/infer", strings.NewReader("x"))
	req.Header.Set(DeploymentHeader, "dep-1")
	req.Header.Set("Authorization", "Bearer mbx_secret")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != `echo /infer auth=""` || resp.ProtoMajor != 2 {
		t.Fatalf("inference: %d %s proto %s", resp.StatusCode, b, resp.Proto)
	}

	// A client with a node certificate (not the dashboard) is rejected.
	creds, _ := pki.LoadNodeCredentials(filepath.Join(dataDir, PKIDir))
	bad := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: ca.Pool(), Certificates: []tls.Certificate{creds.TLSCertificate()}, ServerName: "127.0.0.1", InsecureSkipVerify: true}}}
	if r, err := bad.Post("https://"+listen+"/d/fake/infer", "text/plain", strings.NewReader("x")); err == nil {
		r.Body.Close()
		t.Fatal("non-dashboard client accepted")
	}

	// Health endpoint.
	hr, err := http.Get("http://" + health + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	hb, _ := io.ReadAll(hr.Body)
	hr.Body.Close()
	if !strings.Contains(string(hb), `"connected":true`) {
		t.Fatalf("healthz = %s", hb)
	}

	dash.out <- &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Remove{Remove: &modelboxv1.Remove{Revision: 2, DeploymentId: "dep-1"}}}
	dash.next(t, statusIs("dep-1", phaseRemoved))
	if registeredFake.has("e2e-model") {
		t.Fatal("model not removed")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("agent did not shut down")
	}
	st, err := NewStateStore(dataDir).Load()
	if err != nil || st.Revision != 2 || len(st.Deployments) != 0 || st.NodeID != testNodeID {
		t.Fatalf("state = %+v %v", st, err)
	}
}

func TestCredentialsFromResponseRejectsWrongCA(t *testing.T) {
	ca, _ := pki.NewCA()
	other, _ := pki.NewCA()
	key, _ := pki.NewKey()
	csr, _ := pki.CreateCSR(key, []string{"127.0.0.1"})
	cert, err := ca.SignNodeCSR(csr, testNodeID, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := credentialsFromResponse(key, testNodeID, cert.Raw, ca.Cert.Raw, ca.Fingerprint()); err != nil {
		t.Fatalf("valid response rejected: %v", err)
	}
	if _, err := credentialsFromResponse(key, testNodeID, cert.Raw, other.Cert.Raw, ca.Fingerprint()); err == nil {
		t.Fatal("CA with wrong fingerprint accepted")
	}
	other2, _ := pki.NewKey()
	if _, err := credentialsFromResponse(other2, testNodeID, cert.Raw, ca.Cert.Raw, ca.Fingerprint()); err == nil {
		t.Fatal("certificate for another key accepted")
	}
	if _, err := credentialsFromResponse(key, "11111111-1111-4111-8111-111111111111", cert.Raw, ca.Cert.Raw, ca.Fingerprint()); err == nil {
		t.Fatal("wrong node id accepted")
	}
}
