package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/ollama"
	"github.com/finn-freitag/modelbox/internal/drivers/whispercpp"
)

const sampleConfig = `
dashboard: dash.example.com
enroll_token: mbx1.abc.def
data_dir: /var/lib/modelbox
advertise_url: https://10.0.0.5:7444
max_body_size: 32M
request_timeout: 10m
limits: { ram: 16G, disk: 100G, cpu_threads: 8 }
drivers:
  ollama: { url: http://ollama:11434 }
  whispercpp:
    url: http://whisper:8080
    models_dir: /models/whisper
`

func TestParseConfig(t *testing.T) {
	c, err := ParseConfig([]byte(sampleConfig))
	if err != nil {
		t.Fatal(err)
	}
	if c.Dashboard != "dash.example.com:7443" {
		t.Errorf("dashboard = %q (default port not added)", c.Dashboard)
	}
	if c.MaxBodySize.Bytes() != 32<<20 || c.RequestTimeout != 10*time.Minute {
		t.Errorf("size/timeout = %d %v", c.MaxBodySize, c.RequestTimeout)
	}
	if c.Limits.RAM.Bytes() != 16<<30 || c.Limits.Disk.Bytes() != 100<<30 || c.Limits.CPUThreads != 8 {
		t.Errorf("limits = %+v", c.Limits)
	}
	if got := c.DriverNames(); len(got) != 2 || got[0] != "ollama" || got[1] != "whispercpp" {
		t.Errorf("drivers = %v", got)
	}
	if c.Listen != DefaultListen || c.HealthListen != DefaultHealthListen || c.DiskPath != "/var/lib/modelbox" {
		t.Errorf("defaults: %q %q %q", c.Listen, c.HealthListen, c.DiskPath)
	}
	p := c.Limits.Proto()
	if p.GetMaxRamBytes() != 16<<30 || p.GetCpuThreads() != 8 {
		t.Errorf("proto = %v", p)
	}
}

func TestParseConfigDefaultMaxBody(t *testing.T) {
	c, err := ParseConfig([]byte("dashboard: d:7443\ndrivers: {ollama: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxBodySize.Bytes() != 64<<20 || c.RequestTimeout != DefaultRequestTimeout || c.DataDir != DefaultDataDir {
		t.Errorf("defaults: %d %v %s", c.MaxBodySize, c.RequestTimeout, c.DataDir)
	}
}

func TestParseConfigErrors(t *testing.T) {
	cases := map[string]string{
		"unknown field":   "dashboard: d:1\nfoo: 1\ndrivers: {ollama: {}}\n",
		"no dashboard":    "drivers: {ollama: {}}\n",
		"no drivers":      "dashboard: d:1\n",
		"unknown driver":  "dashboard: d:1\ndrivers: {vllm: {}}\n",
		"bad size":        "dashboard: d:1\nmax_body_size: lots\ndrivers: {ollama: {}}\n",
		"http advertise":  "dashboard: d:1\nadvertise_url: http://x:7444\ndrivers: {ollama: {}}\n",
		"advertise path":  "dashboard: d:1\nadvertise_url: https://x:7444/foo\ndrivers: {ollama: {}}\n",
		"relative data":   "dashboard: d:1\ndata_dir: data\ndrivers: {ollama: {}}\n",
		"scheme in dash":  "dashboard: https://d:7443\ndrivers: {ollama: {}}\n",
		"negative limit":  "dashboard: d:1\nlimits: {cpu_threads: -1}\ndrivers: {ollama: {}}\n",
		"bad token":       "dashboard: d:1\nenroll_token: xyz\ndrivers: {ollama: {}}\n",
		"two documents":   "dashboard: d:1\ndrivers: {ollama: {}}\n---\ndashboard: e:1\n",
		"unknown limit":   "dashboard: d:1\nlimits: {gpus: 1}\ndrivers: {ollama: {}}\n",
		"bad duration":    "dashboard: d:1\nrequest_timeout: soon\ndrivers: {ollama: {}}\n",
		"bad listen":      "dashboard: d:1\nlisten: 7444\ndrivers: {ollama: {}}\n",
		"bad health addr": "dashboard: d:1\nhealth_listen: localhost\ndrivers: {ollama: {}}\n",
	}
	for name, y := range cases {
		if _, err := ParseConfig([]byte(y)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestLoadConfigEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "node.yaml")
	os.WriteFile(path, []byte(sampleConfig), 0o600)
	tokFile := filepath.Join(dir, "token")
	os.WriteFile(tokFile, []byte("mbx1.from.file\n"), 0o600)
	env := []string{
		"MODELBOX_NODE_DASHBOARD=other:9443",
		"MODELBOX_NODE_ENROLL_TOKEN_FILE=" + tokFile,
		"MODELBOX_NODE_LIMITS_RAM=8G",
		"MODELBOX_NODE_LIMITS_NUM_PARALLEL=2",
		"MODELBOX_NODE_MAX_BODY_SIZE=1G",
		"MODELBOX_NODE_REQUEST_TIMEOUT=1h",
		"MODELBOX_NODE_OLLAMA_URL=http://127.0.0.1:11434",
		"MODELBOX_NODE_WHISPERCPP_MODELS_DIR=/x/whisper",
		"UNRELATED=1",
	}
	c, err := LoadConfig(path, false, env)
	if err != nil {
		t.Fatal(err)
	}
	if c.Dashboard != "other:9443" || c.EnrollToken != "mbx1.from.file" || c.Limits.RAM.Bytes() != 8<<30 ||
		c.Limits.NumParallel != 2 || c.MaxBodySize.Bytes() != 1<<30 || c.RequestTimeout != time.Hour {
		t.Fatalf("overrides not applied: %+v", c)
	}
	n := c.Drivers["ollama"]
	if len(n.Content) != 2 || n.Content[1].Value != "http://127.0.0.1:11434" {
		t.Fatalf("ollama url override: %+v", n.Content)
	}
	w := c.Drivers["whispercpp"]
	found := false
	for i := 0; i+1 < len(w.Content); i += 2 {
		if w.Content[i].Value == "models_dir" && w.Content[i+1].Value == "/x/whisper" {
			found = true
		}
	}
	if !found {
		t.Fatal("whispercpp models_dir override missing")
	}
}

func TestLoadConfigEnvOnly(t *testing.T) {
	env := []string{"MODELBOX_NODE_DASHBOARD=d", "MODELBOX_NODE_DRIVERS=ollama, whispercpp", "MODELBOX_NODE_OLLAMA_URL=http://o:1"}
	c, err := LoadConfig(filepath.Join(t.TempDir(), "missing.yaml"), true, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Drivers) != 2 || c.Dashboard != "d:7443" {
		t.Fatalf("cfg = %+v", c)
	}
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "missing.yaml"), false, env); err == nil {
		t.Fatal("missing explicit config must fail")
	}
	if _, err := LoadConfig("", true, []string{"MODELBOX_NODE_DASHBOARD=d", "MODELBOX_NODE_DRIVERS=ollama", "MODELBOX_NODE_LIMITS_RAM=x"}); err == nil ||
		!strings.Contains(err.Error(), "LIMITS_RAM") {
		t.Fatalf("bad env size: %v", err)
	}
}

func TestResolveAdvertiseURL(t *testing.T) {
	c := &Config{AdvertiseURL: "https://n.example:7444/", Listen: ":7444"}
	if u, _ := c.ResolveAdvertiseURL(); u != "https://n.example:7444" {
		t.Fatalf("u = %s", u)
	}
	c.AdvertiseURL = ""
	u, err := c.ResolveAdvertiseURL()
	if err == nil && (!strings.HasPrefix(u, "https://") || !strings.HasSuffix(u, ":7444")) {
		t.Fatalf("detected %s", u)
	}
}

func TestExampleConfigParses(t *testing.T) {
	data, err := os.ReadFile("../../deploy/node/node.yaml.example")
	if err != nil {
		t.Skip(err)
	}
	c, err := ParseConfig(data)
	if err != nil {
		t.Fatalf("node.yaml.example: %v", err)
	}
	var oc ollama.Config
	on := c.Drivers["ollama"]
	if err := drivers.DecodeConfig(&on, &oc); err != nil {
		t.Fatal(err)
	}
	var wc whispercpp.Config
	wn := c.Drivers["whispercpp"]
	if err := drivers.DecodeConfig(&wn, &wc); err != nil || wc.MaxDownloadSize.Bytes() != 4<<30 {
		t.Fatalf("whispercpp section: %v %+v", err, wc)
	}
}
