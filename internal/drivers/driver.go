// Package drivers defines the interface between the node agent and AI
// backends ("drivers": ollama, whisper.cpp,
// stable-diffusion.cpp) plus a registry of driver
// factories.
//
// Implementations live in sub-packages (drivers/ollama, drivers/whispercpp)
// and register themselves in init():
//
//	func init() { drivers.Register("ollama", New) }
//
// The agent blank-imports the implementation packages and instantiates the
// drivers enabled in node.yaml with drivers.New(name, env, cfg).
//
// Drivers only manage models (pull/download, verify, delete, list) and
// describe how to reach the backend for inference; the agent core owns the
// control stream, the reconciler, persistence and the inference proxy.
package drivers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	"gopkg.in/yaml.v3"

	"github.com/finn-freitag/modelbox/internal/catalog"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// Deployment is the control-plane deployment spec a driver acts on.
type Deployment = modelboxv1.Deployment

// ModelKey returns the driver-level identity of d's model: the ollama name
// or the file name. Deployments with equal keys share one installed model,
// which the agent uses for reference counting before calling Remove.
// A model of several files is identified by all of them (catalog.FileSetKey);
// see ArtifactKeys for the parts. It returns "" if d has no model reference.
func ModelKey(d *Deployment) string {
	switch r := d.GetModelRef().GetRef().(type) {
	case *modelboxv1.ModelRef_Ollama:
		return r.Ollama.GetName()
	case *modelboxv1.ModelRef_File:
		return r.File.GetFilename()
	case *modelboxv1.ModelRef_Files:
		parts := make([][2]string, 0, len(r.Files.GetFiles()))
		for _, f := range r.Files.GetFiles() {
			parts = append(parts, [2]string{f.GetRole(), f.GetFilename()})
		}
		return catalog.FileSetKey(parts)
	}
	return ""
}

// SDCPPFile is the path of a part of an image model below the driver's models
// dir, which is also its identity and sd-server's id for it.
func SDCPPFile(f *modelboxv1.FileModel) string {
	return catalog.SDCPPRoles[f.GetRole()] + "/" + f.GetFilename()
}

// ArtifactKeys returns what is stored on the node for d, as reported by List:
// the ModelKey, or every file of a model that consists of several. Artifacts
// are shared between deployments and removed with the last one.
func ArtifactKeys(d *Deployment) []string {
	if set := d.GetModelRef().GetFiles(); set != nil {
		out := make([]string, 0, len(set.GetFiles()))
		for _, f := range set.GetFiles() {
			out = append(out, SDCPPFile(f))
		}
		return out
	}
	if k := ModelKey(d); k != "" {
		return []string{k}
	}
	return nil
}

// WriteError writes the node's JSON error format {"error": "...", "code": "..."}.
func WriteError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "code": code})
}

// ProgressFunc reports download progress in bytes; total is 0 if unknown.
// Implementations should call it at most a few times per second.
type ProgressFunc func(done, total int64)

// Driver is one AI backend on a node. All methods must be safe for
// concurrent use; the agent may call Ensure/Remove for different
// deployments in parallel.
type Driver interface {
	// Name returns the registry name, e.g. "ollama".
	Name() string

	// Probe checks the backend and returns version, health and
	// capabilities. An unreachable backend yields Healthy=false with a
	// Message rather than an error; errors are for unexpected failures.
	Probe(ctx context.Context) (DriverInfo, error)

	// Ensure makes the model of d present and verified (ollama digest /
	// file sha256). It is idempotent: an already present, verified model
	// returns quickly. progress may be nil.
	Ensure(ctx context.Context, d *Deployment, progress ProgressFunc) error

	// Remove deletes the model of d. The agent only calls it when no other
	// deployment references the same model (it tracks references); a
	// missing model is not an error.
	Remove(ctx context.Context, d *Deployment) error

	// List returns the models present in the backend.
	List(ctx context.Context) ([]InstalledModel, error)

	// Loaded returns the models currently loaded into memory.
	Loaded(ctx context.Context) ([]LoadedModel, error)

	// ProxyTarget is the backend base URL inference requests are proxied to.
	ProxyTarget() *url.URL

	// AllowedPaths lists the exact upstream paths the inference proxy may
	// forward (e.g. "/api/chat"). Model management paths must never be
	// included.
	AllowedPaths() []string
}

// DriverInfo is the result of Probe.
type DriverInfo struct {
	Name    string
	Version string
	Healthy bool
	// Message explains an unhealthy state (or carries a short note).
	Message string
	// Capabilities are catalog capability names (chat, embeddings, stt, ...).
	Capabilities []string
	// GPUs detected by the backend, if it reports them.
	GPUs []GPU
}

// GPU describes a GPU visible to a backend.
type GPU struct {
	Vendor    string
	Name      string
	VRAMBytes int64
}

// Proto converts to the wire type.
func (i DriverInfo) Proto() *modelboxv1.DriverInfo {
	return &modelboxv1.DriverInfo{
		Name:         i.Name,
		Version:      i.Version,
		Healthy:      i.Healthy,
		Message:      i.Message,
		Capabilities: append([]string(nil), i.Capabilities...),
	}
}

// InstalledModel is a model present in a backend.
type InstalledModel struct {
	// Model is the driver-specific name: ollama name ("qwen3:0.6b") or
	// whisper file name ("ggml-base.bin").
	Model string
	// Digest is "sha256:<hex>" (ollama manifest digest or file hash) when known.
	Digest     string
	SizeBytes  int64
	ModifiedAt time.Time
}

// LoadedModel is a model currently loaded into RAM/VRAM.
type LoadedModel struct {
	Model     string
	SizeBytes int64
	VRAMBytes int64
	// ExpiresAt is when the backend unloads the model; zero = never/unknown.
	ExpiresAt time.Time
}

// Proto converts to the wire type; driver is the owning driver's name.
func (m LoadedModel) Proto(driver string) *modelboxv1.LoadedModel {
	lm := &modelboxv1.LoadedModel{
		Driver:    driver,
		Model:     m.Model,
		SizeBytes: m.SizeBytes,
		VramBytes: m.VRAMBytes,
	}
	if !m.ExpiresAt.IsZero() {
		lm.ExpiresAt = timestamppb.New(m.ExpiresAt)
	}
	return lm
}

// Env carries shared services handed to driver factories.
type Env struct {
	// Logger is pre-tagged with the driver name.
	Logger *slog.Logger
	// DataDir is a private, persistent directory for this driver.
	DataDir string
	// HTTPClient is used for backend API calls and downloads. Downloads
	// must still enforce the catalog host allowlist.
	HTTPClient *http.Client
}

// Factory creates a driver from its node.yaml section (nil if the section
// is empty). Use DecodeConfig to decode cfg strictly.
type Factory func(env Env, cfg *yaml.Node) (Driver, error)

var (
	mu        sync.RWMutex
	factories = map[string]Factory{}
)

// Register makes a driver factory available under name. It panics if name
// is empty, f is nil or name is already registered (programming errors in
// init functions).
func Register(name string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	if name == "" || f == nil {
		panic("drivers: Register with empty name or nil factory")
	}
	if _, dup := factories[name]; dup {
		panic("drivers: duplicate registration of " + name)
	}
	factories[name] = f
}

// Get returns the factory registered under name.
func Get(name string) (Factory, bool) {
	mu.RLock()
	defer mu.RUnlock()
	f, ok := factories[name]
	return f, ok
}

// Names returns the registered driver names, sorted.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(factories))
	for n := range factories {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// New instantiates the driver registered under name.
func New(name string, env Env, cfg *yaml.Node) (Driver, error) {
	f, ok := Get(name)
	if !ok {
		return nil, fmt.Errorf("drivers: unknown driver %q (registered: %v)", name, Names())
	}
	d, err := f(env, cfg)
	if err != nil {
		return nil, fmt.Errorf("drivers: %s: %w", name, err)
	}
	return d, nil
}

// DecodeConfig strictly decodes a driver's node.yaml section into v
// (unknown fields are errors). A nil or empty node leaves v unchanged.
func DecodeConfig(cfg *yaml.Node, v any) error {
	if cfg == nil || cfg.Kind == 0 {
		return nil
	}
	// yaml.Node.Decode has no KnownFields option; re-encode and decode
	// strictly instead.
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("drivers: config: %w", err)
	}
	return nil
}
