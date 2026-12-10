package drivers

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

type fakeDriver struct{ url string }

func (fakeDriver) Name() string                                            { return "fake" }
func (fakeDriver) Probe(context.Context) (DriverInfo, error)               { return DriverInfo{Healthy: true}, nil }
func (fakeDriver) Ensure(context.Context, *Deployment, ProgressFunc) error { return nil }
func (fakeDriver) Remove(context.Context, *Deployment) error               { return nil }
func (fakeDriver) List(context.Context) ([]InstalledModel, error)          { return nil, nil }
func (fakeDriver) Loaded(context.Context) ([]LoadedModel, error)           { return nil, nil }
func (f fakeDriver) ProxyTarget() *url.URL                                 { u, _ := url.Parse(f.url); return u }
func (fakeDriver) AllowedPaths() []string                                  { return []string{"/api/chat"} }

func TestRegistry(t *testing.T) {
	type cfg struct {
		URL string `yaml:"url"`
	}
	// The registry is process-global: unregister so the test can run again
	// with -count>1 (the duplicate-Register check below would panic otherwise).
	t.Cleanup(func() {
		mu.Lock()
		delete(factories, "fake-test")
		mu.Unlock()
	})
	Register("fake-test", func(env Env, n *yaml.Node) (Driver, error) {
		c := cfg{URL: "http://default:1"}
		if err := DecodeConfig(n, &c); err != nil {
			return nil, err
		}
		return fakeDriver{url: c.URL}, nil
	})
	if !slices.Contains(Names(), "fake-test") {
		t.Fatalf("Names() = %v", Names())
	}
	if _, ok := Get("fake-test"); !ok {
		t.Fatal("Get failed")
	}

	var node yaml.Node
	if err := yaml.Unmarshal([]byte("url: http://ollama:11434\n"), &node); err != nil {
		t.Fatal(err)
	}
	d, err := New("fake-test", Env{}, node.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	if d.ProxyTarget().Host != "ollama:11434" {
		t.Errorf("config not applied: %v", d.ProxyTarget())
	}
	if d, err := New("fake-test", Env{}, nil); err != nil || d.ProxyTarget().Host != "default:1" {
		t.Errorf("nil config: %v %v", d, err)
	}

	var bad yaml.Node
	_ = yaml.Unmarshal([]byte("url: x\nbogus: 1\n"), &bad)
	if _, err := New("fake-test", Env{}, bad.Content[0]); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("unknown config field accepted: %v", err)
	}
	if _, err := New("missing", Env{}, nil); err == nil {
		t.Error("unknown driver accepted")
	}

	defer func() {
		if recover() == nil {
			t.Error("duplicate Register did not panic")
		}
	}()
	Register("fake-test", func(Env, *yaml.Node) (Driver, error) { return nil, nil })
}

func TestModelKeyAndProto(t *testing.T) {
	o := &Deployment{ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Ollama{Ollama: &modelboxv1.OllamaModel{Name: "qwen3:0.6b"}}}}
	f := &Deployment{ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{File: &modelboxv1.FileModel{Filename: "ggml-base.bin"}}}}
	if ModelKey(o) != "qwen3:0.6b" || ModelKey(f) != "ggml-base.bin" || ModelKey(&Deployment{}) != "" {
		t.Error("ModelKey wrong")
	}
	exp := time.Unix(1700000000, 0)
	lm := LoadedModel{Model: "m", SizeBytes: 1, VRAMBytes: 2, ExpiresAt: exp}.Proto("ollama")
	if lm.GetDriver() != "ollama" || !lm.GetExpiresAt().AsTime().Equal(exp) {
		t.Errorf("LoadedModel.Proto = %v", lm)
	}
	if (LoadedModel{}).Proto("x").ExpiresAt != nil {
		t.Error("zero ExpiresAt must stay unset")
	}
	if (DriverInfo{Name: "ollama", Capabilities: []string{"chat"}}).Proto().GetCapabilities()[0] != "chat" {
		t.Error("DriverInfo.Proto wrong")
	}
}
