package node

import (
	"context"
	"errors"
	"net/url"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/finn-freitag/modelbox/internal/drivers"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// fakeDriver is an in-memory driver for reconciler and agent tests. Models
// are keyed by drivers.ModelKey.
type fakeDriver struct {
	name   string
	target *url.URL

	mu        sync.Mutex
	installed map[string]bool
	ensures   map[string]int
	removes   []string
	// fail makes Ensure fail for a model key (consumed per call when
	// failTimes > 0, forever otherwise).
	fail      map[string]error
	failTimes map[string]int
	// block, if set for a key, makes Ensure wait until the channel is
	// closed or ctx ends.
	block map[string]chan struct{}
}

type permErr struct{ msg string }

func (e *permErr) Error() string   { return e.msg }
func (e *permErr) Permanent() bool { return true }

func newFakeDriver(name string) *fakeDriver {
	return &fakeDriver{name: name, installed: map[string]bool{}, ensures: map[string]int{},
		fail: map[string]error{}, failTimes: map[string]int{}, block: map[string]chan struct{}{},
		target: &url.URL{Scheme: "http", Host: "127.0.0.1:1"}}
}

func (f *fakeDriver) Name() string { return f.name }
func (f *fakeDriver) Probe(context.Context) (drivers.DriverInfo, error) {
	return drivers.DriverInfo{Name: f.name, Version: "1", Healthy: true, Capabilities: []string{"chat"}}, nil
}

func (f *fakeDriver) Ensure(ctx context.Context, d *drivers.Deployment, progress drivers.ProgressFunc) error {
	k := drivers.ModelKey(d)
	f.mu.Lock()
	f.ensures[k]++
	ch := f.block[k]
	err := f.fail[k]
	if err != nil && f.failTimes[k] > 0 {
		f.failTimes[k]--
		if f.failTimes[k] == 0 {
			delete(f.fail, k)
		}
	}
	f.mu.Unlock()
	if progress != nil {
		progress(10, 100)
	}
	if ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	if progress != nil {
		progress(100, 100)
	}
	f.mu.Lock()
	f.installed[k] = true
	f.mu.Unlock()
	return nil
}

func (f *fakeDriver) Remove(ctx context.Context, d *drivers.Deployment) error {
	k := drivers.ModelKey(d)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, k)
	delete(f.installed, k)
	return nil
}

func (f *fakeDriver) List(context.Context) ([]drivers.InstalledModel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []drivers.InstalledModel
	for k := range f.installed {
		out = append(out, drivers.InstalledModel{Model: k, SizeBytes: 100})
	}
	return out, nil
}

func (f *fakeDriver) Loaded(context.Context) ([]drivers.LoadedModel, error) {
	return []drivers.LoadedModel{{Model: "m", SizeBytes: 10, VRAMBytes: 5}}, nil
}
func (f *fakeDriver) ProxyTarget() *url.URL  { u := *f.target; return &u }
func (f *fakeDriver) AllowedPaths() []string { return []string{"/infer"} }

func (f *fakeDriver) ensureCount(k string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ensures[k]
}

func (f *fakeDriver) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.removes...)
}

func (f *fakeDriver) has(k string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installed[k]
}

// fakeDep builds an ollama-shaped deployment for driver "fake".
func fakeDep(id, model string, rev uint64, disk int64) *modelboxv1.Deployment {
	return &modelboxv1.Deployment{
		Id: id, Driver: "fake", Revision: rev, Slug: id,
		ModelRef:     &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Ollama{Ollama: &modelboxv1.OllamaModel{Name: model}}},
		Requirements: &modelboxv1.Requirements{DiskBytes: disk},
	}
}

// registered fake driver for agent tests (config "fake: {}").
var registeredFake = newFakeDriver("fake")

func init() {
	drivers.Register("fake", func(env drivers.Env, cfg *yaml.Node) (drivers.Driver, error) {
		var c struct {
			URL string `yaml:"url"`
		}
		if err := drivers.DecodeConfig(cfg, &c); err != nil {
			return nil, err
		}
		if c.URL != "" {
			u, err := url.Parse(c.URL)
			if err != nil {
				return nil, err
			}
			registeredFake.target = u
		}
		return registeredFake, nil
	})
}

var errTransient = errors.New("connection refused")
