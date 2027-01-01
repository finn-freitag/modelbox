//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/credentials"

	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

func newJar() http.CookieJar { j, _ := cookiejar.New(nil); return j }

func (c *client) do(method, path string, body any) (int, map[string]any, http.Header) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf {
		req.Header.Set("X-Modelbox-CSRF", "1")
		req.Header.Set("Origin", c.origin)
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m == nil {
		m = map[string]any{"_raw": string(raw)}
	}
	return resp.StatusCode, m, resp.Header
}

func (c *client) login(email, pw string) {
	c.t.Helper()
	if st, body, _ := c.do("POST", "/api/v1/auth/login", map[string]string{"email": email, "password": pw}); st != 200 {
		c.t.Fatalf("login %s: %d %v", email, st, body)
	}
}

// ---------------------------------------------------------------- simulated agent

type agent struct {
	t       *testing.T
	e       *env
	creds   *pki.NodeCredentials
	nodeID  string
	infer   *http.Server
	addr    string
	stream  modelboxv1.Control_ConnectClient
	recv    chan *modelboxv1.DashboardMessage
	chats   atomic.Int32
	lastReq atomic.Value // map[string]any of the last /api/chat body
	// delay (ns) slows /api/chat down; active/maxActive count concurrent chats.
	delay, active, maxActive atomic.Int64
	images                   http.HandlerFunc // serves image jobs
}

func parseDER(b []byte) (*x509.Certificate, error) { return x509.ParseCertificate(b) }

func gwUsageFlush(e *env) { e.usage.Flush(context.Background()) }

// newAgent starts the fake inference server and enrolls via gRPC.
func newAgent(t *testing.T, e *env, token string) *agent {
	a := &agent{t: t, e: e, recv: make(chan *modelboxv1.DashboardMessage, 64)}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a.addr = lis.Addr().String()
	key, _ := pki.NewKey()
	csr, err := pki.CreateCSR(key, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := pki.ParseEnrollToken(token)
	if err != nil {
		t.Fatal(err)
	}
	conn := grpcConn(t, e.grpcAddr, credentials.NewTLS(pki.EnrollClientTLS(tok.CAFingerprint)))
	resp, err := modelboxv1.NewEnrollmentClient(conn).Enroll(context.Background(), &modelboxv1.EnrollRequest{
		Token: token, Csr: csr, AdvertiseUrl: "https://" + a.addr, Hostname: "fake-node", AgentVersion: "test"})
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	cert, _ := parseDER(resp.Certificate)
	caCert, _ := parseDER(resp.CaCertificate)
	a.creds = &pki.NodeCredentials{Key: key, Cert: cert, CA: caCert}
	a.nodeID = resp.NodeId

	mux := http.NewServeMux()
	mux.HandleFunc("POST /d/ollama/api/chat", func(w http.ResponseWriter, r *http.Request) {
		a.chats.Add(1)
		n := a.active.Add(1)
		defer a.active.Add(-1)
		for m := a.maxActive.Load(); n > m && !a.maxActive.CompareAndSwap(m, n); m = a.maxActive.Load() {
		}
		if d := a.delay.Load(); d > 0 {
			time.Sleep(time.Duration(d))
		}
		if r.Header.Get("X-Modelbox-Deployment") == "" {
			http.Error(w, `{"error":"no deployment"}`, 400)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		a.lastReq.Store(body)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "application/x-ndjson")
			for _, tok := range []string{"Hel", "lo"} {
				w.Write([]byte(`{"message":{"role":"assistant","content":"` + tok + `"},"done":false}` + "\n"))
				w.(http.Flusher).Flush()
			}
			w.Write([]byte(`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":2}` + "\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"message":{"role":"assistant","content":"Hello"},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":2}`))
	})
	for _, d := range []string{"sdcpp", "rembg"} {
		mux.HandleFunc("POST /d/"+d+"/v1/images", func(w http.ResponseWriter, r *http.Request) { a.images(w, r) })
	}
	tlsCfg := pki.NodeInferenceServerTLS(caCert, pki.NewCertStore(a.creds.TLSCertificate()))
	a.infer = &http.Server{Handler: mux, TLSConfig: tlsCfg}
	go a.infer.Serve(tls.NewListener(lis, tlsCfg))
	t.Cleanup(func() { a.infer.Close() })
	return a
}

// connect opens the control stream and sends Hello; returns the Welcome.
func (a *agent) connect(actual ...*modelboxv1.DeploymentStatus) *modelboxv1.Welcome {
	a.t.Helper()
	conn := grpcConn(a.t, a.e.grpcAddr, credentials.NewTLS(pki.ControlClientTLS(a.creds.CA, pki.NewCertStore(a.creds.TLSCertificate()))))
	stream, err := modelboxv1.NewControlClient(conn).Connect(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	a.stream = stream
	err = stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Hello{Hello: &modelboxv1.Hello{
		AgentVersion: "test", NodeId: a.nodeID, AdvertiseUrl: "https://" + a.addr, Hostname: "fake-node",
		Hardware: &modelboxv1.Hardware{CpuCores: 8, RamBytes: 32 << 30, DiskFreeBytes: 200 << 30, DiskTotalBytes: 500 << 30},
		Drivers: []*modelboxv1.DriverInfo{{Name: "ollama", Version: "0.40.21", Healthy: true}, {Name: "whispercpp", Healthy: true}, {Name: "sdcpp", Healthy: true},
			{Name: "rembg", Healthy: true}},
		Deployments: actual}}})
	if err != nil {
		a.t.Fatal(err)
	}
	recv := make(chan *modelboxv1.DashboardMessage, 64)
	a.recv = recv
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				close(recv)
				return
			}
			if p := m.GetPing(); p != nil {
				_ = stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Pong{Pong: &modelboxv1.Pong{Nonce: p.Nonce}}})
				continue
			}
			recv <- m
		}
	}()
	m := a.next()
	if m.GetWelcome() == nil {
		a.t.Fatalf("first message %T, want Welcome", m.GetMsg())
	}
	return m.GetWelcome()
}

func (a *agent) next() *modelboxv1.DashboardMessage {
	a.t.Helper()
	select {
	case m, ok := <-a.recv:
		if !ok {
			return nil
		}
		return m
	case <-time.After(5 * time.Second):
		a.t.Fatal("timeout waiting for dashboard message")
	}
	return nil
}

func (a *agent) status(id string, phase modelboxv1.DeploymentPhase, rev uint64) {
	a.t.Helper()
	if err := a.stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_DeploymentStatus{DeploymentStatus: &modelboxv1.DeploymentStatus{
		DeploymentId: id, Phase: phase, Revision: rev}}}); err != nil {
		a.t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ---------------------------------------------------------------- tests

// TestEnrollConcurrent: concurrent enrollments with one token, exactly one wins.
func TestEnrollConcurrent(t *testing.T) {
	e := newEnv(t)
	token := e.enrollToken()
	const n = 8
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key, _ := pki.NewKey()
			csr, _ := pki.CreateCSR(key, []string{"10.0.0.5"})
			_, err := e.core.Enroll(context.Background(), &modelboxv1.EnrollRequest{Token: token, Csr: csr, AdvertiseUrl: "https://10.0.0.5:7444"}, "127.0.0.1")
			if err == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d enrollments succeeded, want exactly 1", ok.Load())
	}
	nodes, _ := e.store.Q().ListNodes(context.Background())
	if len(nodes) != 1 {
		t.Fatalf("%d nodes created", len(nodes))
	}
	// A failed signing must not burn a token.
	token2 := e.enrollToken()
	if _, err := e.core.Enroll(context.Background(), &modelboxv1.EnrollRequest{Token: token2, Csr: []byte("garbage"), AdvertiseUrl: "https://10.0.0.6:7444"}, ""); err == nil {
		t.Fatal("garbage CSR accepted")
	}
	key, _ := pki.NewKey()
	csr, _ := pki.CreateCSR(key, []string{"10.0.0.6"})
	if _, err := e.core.Enroll(context.Background(), &modelboxv1.EnrollRequest{Token: token2, Csr: csr, AdvertiseUrl: "https://10.0.0.6:7444"}, ""); err != nil {
		t.Fatalf("token burned by failed attempt: %v", err)
	}
	// SAN not matching advertise host is refused.
	token3 := e.enrollToken()
	csr, _ = pki.CreateCSR(key, []string{"evil.example"})
	if _, err := e.core.Enroll(context.Background(), &modelboxv1.EnrollRequest{Token: token3, Csr: csr, AdvertiseUrl: "https://10.0.0.7:7444"}, ""); err == nil {
		t.Fatal("CSR with foreign SAN accepted")
	}
}

// TestAgentFlow: enroll over gRPC, Hello/Welcome, deploy → Apply, READY,
// inference through the OpenAI API over mTLS, revocation.
func TestAgentFlow(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	w := a.connect()
	if w.NodeId != a.nodeID || len(w.Deployments) != 0 {
		t.Fatalf("welcome %+v", w)
	}
	eventually(t, "node online", func() bool { return e.core.Online(a.nodeID) })

	admin := e.client()
	admin.login(adminEmail, adminPassword)
	// The bootstrap admin with a configured password need not change it.
	st, body, _ := admin.do("POST", "/api/v1/deployments", map[string]any{"template_id": "qwen3-0.6b", "defaults": map[string]any{"temperature": 0.3}})
	if st != 201 {
		t.Fatalf("create deployment: %d %v", st, body)
	}
	depID := body["id"].(string)
	if body["node_id"] != a.nodeID || body["status"].(map[string]any)["phase"] != "pending" {
		t.Fatalf("deployment %v", body)
	}
	m := a.next()
	ap := m.GetApply()
	if ap == nil || ap.Deployment.Id != depID || ap.Deployment.GetModelRef().GetOllama().GetName() != "qwen3:0.6b" || ap.Revision != uint64(ap.Deployment.Revision) {
		t.Fatalf("apply %+v", m)
	}
	if ap.Deployment.LoadParams.GetNumCtx() == 0 {
		t.Error("load params missing num_ctx")
	}
	a.status(depID, modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY, ap.Revision)
	eventually(t, "deployment ready", func() bool {
		d, _ := e.store.Q().GetDeployment(context.Background(), depID)
		return d != nil && d.Phase() == store.PhaseReady
	})

	// API key for inference.
	st, body, _ = admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true})
	if st != 201 {
		t.Fatalf("create key: %d %v", st, body)
	}
	key := body["secret"].(string)
	api := &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: key}

	st, body, _ = api.do("GET", "/v1/models", nil)
	if st != 200 || len(body["data"].([]any)) != 1 {
		t.Fatalf("/v1/models: %d %v", st, body)
	}
	st, body, _ = api.do("POST", "/v1/chat/completions", map[string]any{"model": "qwen3-0.6b", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "top_k": 7})
	if st != 200 {
		t.Fatalf("chat: %d %v", st, body)
	}
	if c := body["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]; c != "Hello" {
		t.Fatalf("content %v", c)
	}
	sent := a.lastReq.Load().(map[string]any)
	opts := sent["options"].(map[string]any)
	if sent["model"] != "qwen3:0.6b" || opts["temperature"] != 0.3 || opts["top_k"] != float64(7) {
		t.Fatalf("upstream request %v", sent)
	}
	// Option bound violation is a 400 with OpenAI envelope.
	st, body, _ = api.do("POST", "/v1/chat/completions", map[string]any{"model": "qwen3-0.6b", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "options": map[string]any{"bogus": 1}})
	if st != 400 || body["error"].(map[string]any)["code"] != "invalid_option" {
		t.Fatalf("bad option: %d %v", st, body)
	}
	// Streaming.
	req, _ := http.NewRequest("POST", e.http.URL+"/v1/chat/completions", strings.NewReader(`{"model":"qwen3-0.6b","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(raw), `"content":"Hel"`) || !strings.HasSuffix(strings.TrimSpace(string(raw)), "data: [DONE]") || !strings.Contains(string(raw), `"total_tokens":7`) {
		t.Fatalf("stream body %s", raw)
	}
	// Native API via session (playground) with CSRF header.
	st, body, _ = admin.do("POST", "/api/v1/models/qwen3-0.6b/chat", map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 200 || body["message"].(map[string]any)["content"] != "Hello" {
		t.Fatalf("native chat: %d %v", st, body)
	}
	// Session without CSRF header is refused.
	noCSRF := *admin
	noCSRF.csrf = false
	if st, _, _ := noCSRF.do("POST", "/api/v1/models/qwen3-0.6b/chat", map[string]any{"messages": []any{}}); st != 403 {
		t.Fatalf("missing CSRF accepted: %d", st)
	}

	// Revocation: stream closed, inference refused immediately.
	before := a.chats.Load()
	if _, err := e.core.RevokeNode(context.Background(), e.adminActor(), a.nodeID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "stream closed", func() bool { return !e.core.Online(a.nodeID) })
	st, body, _ = api.do("POST", "/v1/chat/completions", map[string]any{"model": "qwen3-0.6b", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
	if st != 503 || a.chats.Load() != before {
		t.Fatalf("inference after revoke: %d %v (chats %d→%d)", st, body, before, a.chats.Load())
	}
	// Reconnect with the revoked cert is rejected.
	conn := grpcConn(t, e.grpcAddr, credentials.NewTLS(pki.ControlClientTLS(a.creds.CA, pki.NewCertStore(a.creds.TLSCertificate()))))
	s2, err := modelboxv1.NewControlClient(conn).Connect(context.Background())
	if err == nil {
		_ = s2.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Hello{Hello: &modelboxv1.Hello{NodeId: a.nodeID}}})
		_, err = s2.Recv()
	}
	if err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("revoked node could connect: %v", err)
	}

	// Usage was recorded.
	gwUsageFlush(e)
	st, body, _ = admin.do("GET", "/api/v1/usage?group_by=total", nil)
	if st != 200 || body["totals"].(map[string]any)["requests"].(float64) < 2 {
		t.Fatalf("usage %d %v", st, body)
	}
}

// TestRemovalFlow: delete → Remove → REMOVED deletes the row; deleting rows
// unknown to a reconnecting agent are dropped.
func TestRemovalFlow(t *testing.T) {
	e := newEnv(t)
	a := newAgent(t, e, e.enrollToken())
	a.connect()
	eventually(t, "online", func() bool { return e.core.Online(a.nodeID) })
	ctx := context.Background()
	d, err := e.core.CreateDeployment(ctx, e.adminActor(), core.DeploymentInput{TemplateID: "all-minilm-22m"})
	if err != nil {
		t.Fatal(err)
	}
	ap := a.next().GetApply()
	if _, _, err := e.core.DeleteDeployment(ctx, e.adminActor(), d.ID, false); err != nil {
		t.Fatal(err)
	}
	rm := a.next().GetRemove()
	if rm == nil || rm.DeploymentId != d.ID || rm.Revision <= ap.Revision {
		t.Fatalf("remove %+v (apply rev %d)", rm, ap.Revision)
	}
	a.status(d.ID, modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVED, rm.Revision)
	eventually(t, "row deleted", func() bool {
		_, err := e.store.Q().GetDeployment(ctx, d.ID)
		return err != nil
	})
	// Unknown deployment reported by the agent → Remove sent back.
	a.status("11111111-2222-4333-8444-555555555555", modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY, 1)
	if m := a.next().GetRemove(); m == nil || m.DeploymentId != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("expected Remove for unknown deployment, got %+v", m)
	}
	// Welcome after reconnect lists current desired state.
	d2, err := e.core.CreateDeployment(ctx, e.adminActor(), core.DeploymentInput{TemplateID: "all-minilm-22m"})
	if err != nil {
		t.Fatal(err)
	}
	if d2.Slug != "all-minilm-22m" {
		t.Errorf("slug %q not reused after removal", d2.Slug)
	}
	a.next()
	w := a.connect() // new session replaces the old one
	if len(w.Deployments) != 1 || w.Deployments[0].Id != d2.ID {
		t.Fatalf("welcome after reconnect %+v", w)
	}
}
