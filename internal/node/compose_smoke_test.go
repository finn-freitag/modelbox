package node

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// TestComposeSmoke acts as a dashboard for a real node started with
// deploy/node/docker-compose.yml. Opt-in: set MODELBOX_SMOKE_DIR (the test
// writes the enrollment token to $MODELBOX_SMOKE_DIR/token and waits for the
// node), MODELBOX_SMOKE_NODE_URL (https://host:port of the node) and
// optionally MODELBOX_SMOKE_LISTEN (default :17443) and MODELBOX_SMOKE_WAV
// (audio file for a transcription request).
func TestComposeSmoke(t *testing.T) {
	dir, nodeURL := os.Getenv("MODELBOX_SMOKE_DIR"), os.Getenv("MODELBOX_SMOKE_NODE_URL")
	if dir == "" || nodeURL == "" {
		t.Skip("MODELBOX_SMOKE_DIR / MODELBOX_SMOKE_NODE_URL not set")
	}
	listen := os.Getenv("MODELBOX_SMOKE_LISTEN")
	if listen == "" {
		listen = ":17443"
	}
	ca, _ := pki.NewCA()
	serverCert, _ := ca.IssueServerCert(nil)
	tok, _ := pki.NewEnrollToken(ca.Fingerprint())
	dash := &fakeDashboard{ca: ca, token: tok, hello: make(chan *modelboxv1.Hello, 1),
		in: make(chan *modelboxv1.AgentMessage, 256), out: make(chan *modelboxv1.DashboardMessage, 8), peerID: make(chan string, 4)}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(pki.DashboardGRPCServerTLS(ca.Cert, pki.NewCertStore(serverCert)))))
	modelboxv1.RegisterEnrollmentServer(gs, dash)
	modelboxv1.RegisterControlServer(gs, dash)
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		t.Fatal(err)
	}
	go gs.Serve(ln)
	defer gs.Stop()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(tok.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Log("token written; start the node now")

	var nodeID string
	select {
	case nodeID = <-dash.peerID:
	case <-time.After(10 * time.Minute):
		t.Fatal("node did not connect")
	}
	hello := <-dash.hello
	t.Logf("hello: node=%s hw=%v drivers=%v", nodeID, hello.GetHardware(), hello.GetDrivers())

	ollamaDep := &modelboxv1.Deployment{Id: "smoke-chat", Driver: "ollama", Revision: 1, Slug: "smollm2-135m",
		ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Ollama{Ollama: &modelboxv1.OllamaModel{
			Name: "smollm2:135m", Digest: "sha256:9077fe9d2ae1a4a41a868836b56b8163731a8fe16621397028c2c76f838c6907"}}},
		Requirements: &modelboxv1.Requirements{DiskBytes: 300 << 20}}
	whisperDep := &modelboxv1.Deployment{Id: "smoke-stt", Driver: "whispercpp", Revision: 1, Slug: "whisper-tiny-en",
		ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{File: &modelboxv1.FileModel{
			Url:      "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-tiny.en-q5_1.bin",
			Sha256:   "c77c5766f1cef09b6b7d47f21b546cbddd4157886b3b5d6d4f709e91e66c7c2b",
			Filename: "ggml-tiny.en-q5_1.bin"}}},
		Requirements: &modelboxv1.Requirements{DiskBytes: 32 << 20}}
	dash.out <- &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Welcome{Welcome: &modelboxv1.Welcome{
		NodeId: nodeID, Revision: 1, Deployments: []*modelboxv1.Deployment{ollamaDep, whisperDep}}}}

	ready := map[string]bool{}
	deadline := time.After(15 * time.Minute)
	for len(ready) < 2 {
		select {
		case m := <-dash.in:
			if st := m.GetDeploymentStatus(); st != nil {
				t.Logf("status %s %v %d/%d %s", st.GetDeploymentId(), st.GetPhase(), st.GetProgressBytes(), st.GetTotalBytes(), st.GetMessage())
				if st.GetPhase() == phaseReady {
					ready[st.GetDeploymentId()] = true
				}
				// FAILED may be transient (backend still starting); the
				// agent retries, so only the overall deadline fails the test.
			}
		case <-deadline:
			t.Fatal("deployments not ready")
		}
	}

	clientCert, _ := ca.IssueDashboardClientCert()
	hc := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{
		TLSClientConfig: pki.NodeClientTLS(ca.Cert, pki.NewCertStore(clientCert), nodeID, nil), ForceAttemptHTTP2: true}}
	post := func(path, dep, ctype string, body []byte) (int, string) {
		req, _ := http.NewRequest("POST", nodeURL+path, bytes.NewReader(body))
		req.Header.Set(DeploymentHeader, dep)
		req.Header.Set("Content-Type", ctype)
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := post("/d/ollama/api/generate", "smoke-chat", "application/json",
		[]byte(`{"model":"smollm2:135m","prompt":"Say hi","stream":false,"options":{"num_predict":8,"num_ctx":512}}`))
	t.Logf("generate: %d %.200s", code, body)
	if code != 200 || !strings.Contains(body, `"response"`) {
		t.Fatal("generate failed")
	}
	code, body = post("/d/ollama/api/chat", "smoke-chat", "application/json",
		[]byte(`{"model":"smollm2:135m","messages":[{"role":"user","content":"hi"}],"options":{"num_predict":8},"stream":true}`))
	t.Logf("chat stream: %d %.200s", code, body)
	if code != 200 || !strings.Contains(body, `"message"`) {
		t.Fatal("chat streaming failed")
	}
	// Ollama's OpenAI-compatible paths are not used by the dashboard and not
	// reachable through the node proxy.
	if code, _ = post("/d/ollama/v1/chat/completions", "smoke-chat", "application/json", []byte(`{"model":"smollm2:135m","messages":[]}`)); code != 404 {
		t.Fatalf("/v1/chat/completions reachable: %d", code)
	}
	if code, body = post("/d/ollama/api/generate", "smoke-chat", "application/json", []byte(`{"model":"llama3.2:3b","prompt":"x"}`)); code != 403 {
		t.Fatalf("other model: %d %s", code, body)
	}
	if code, _ = post("/d/ollama/api/pull", "smoke-chat", "application/json", []byte(`{"model":"smollm2:135m"}`)); code != 404 {
		t.Fatalf("pull reachable: %d", code)
	}
	if wav := os.Getenv("MODELBOX_SMOKE_WAV"); wav != "" {
		audio, err := os.ReadFile(wav)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile("file", "a.wav")
		fw.Write(audio)
		mw.WriteField("response_format", "json")
		mw.Close()
		code, body = post("/d/whispercpp/inference", "smoke-stt", mw.FormDataContentType(), buf.Bytes())
		t.Logf("transcribe: %d %.200s", code, body)
		if code != 200 || !strings.Contains(body, `"text"`) {
			t.Fatal("transcription failed")
		}
	}

	dash.out <- &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Remove{Remove: &modelboxv1.Remove{Revision: 2, DeploymentId: "smoke-chat"}}}
	dash.out <- &modelboxv1.DashboardMessage{Msg: &modelboxv1.DashboardMessage_Remove{Remove: &modelboxv1.Remove{Revision: 3, DeploymentId: "smoke-stt"}}}
	removed := 0
	for removed < 2 {
		select {
		case m := <-dash.in:
			if m.GetDeploymentStatus().GetPhase() == phaseRemoved {
				removed++
			}
			if hb := m.GetHeartbeat(); hb != nil {
				t.Logf("heartbeat: ram=%d disk_used=%d loaded=%v", hb.GetRamUsedBytes(), hb.GetDiskUsedBytes(), hb.GetLoadedModels())
			}
		case <-time.After(2 * time.Minute):
			t.Fatal("not removed")
		}
	}
	fmt.Println("compose smoke test passed")
}
