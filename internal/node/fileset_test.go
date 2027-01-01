package node

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// fileSetDriver stores the files of multi-file models.
type fileSetDriver struct{ *fakeDriver }

func (f *fileSetDriver) Ensure(_ context.Context, d *drivers.Deployment, _ drivers.ProgressFunc) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range drivers.ArtifactKeys(d) {
		f.installed[k] = true
		f.ensures[k]++
	}
	return nil
}

func (f *fileSetDriver) Remove(_ context.Context, d *drivers.Deployment) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range drivers.ArtifactKeys(d) {
		delete(f.installed, k)
	}
	return nil
}

func (f *fileSetDriver) files() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range maps.Keys(f.installed) {
		out = append(out, path.Base(k))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// setDep builds a model of a diffusion model and a text encoder, 100 bytes each.
func setDep(id, model, encoder, encoderSHA string) *modelboxv1.Deployment {
	return &modelboxv1.Deployment{Id: id, Driver: "fake", Revision: 1, Slug: id, Requirements: &modelboxv1.Requirements{DiskBytes: 250},
		ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_Files{Files: &modelboxv1.FileSet{Recipe: "r", Files: []*modelboxv1.FileModel{
			{Role: "diffusion_model", Filename: model, Sha256: model, SizeBytes: 100},
			{Role: "llm", Filename: encoder, Sha256: encoderSHA, SizeBytes: 100},
		}}}}}
}

func TestReconcilerSharedFiles(t *testing.T) {
	drv := &fileSetDriver{newFakeDriver("fake")}
	h := startRecDriver(t, t.TempDir(), drv, &modelboxv1.Limits{MaxDiskBytes: 300})
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: setDep("a", "a.gguf", "enc.gguf", "1")})
	h.waitPhase("a", phaseReady)
	// b fits the budget because the encoder is only counted once.
	h.r.Apply(&modelboxv1.Apply{Revision: 2, Deployment: setDep("b", "b.gguf", "enc.gguf", "1")})
	h.waitPhase("b", phaseReady)
	h.r.Apply(&modelboxv1.Apply{Revision: 3, Deployment: setDep("c", "c.gguf", "enc.gguf", "1")})
	if st := h.waitPhase("c", phaseFailed); !strings.Contains(st.GetMessage(), "disk budget") {
		t.Errorf("c: %q", st.GetMessage())
	}
	h.r.Remove(&modelboxv1.Remove{Revision: 4, DeploymentId: "c"})
	h.waitPhase("c", phaseRemoved)
	// The same name with other contents is refused.
	h.r.Apply(&modelboxv1.Apply{Revision: 5, Deployment: setDep("d", "a.gguf", "enc.gguf", "2")})
	if st := h.waitPhase("d", phaseFailed); !strings.Contains(st.GetMessage(), "enc.gguf conflicts") {
		t.Errorf("d: %q", st.GetMessage())
	}
	h.r.Remove(&modelboxv1.Remove{Revision: 6, DeploymentId: "d"})
	h.waitPhase("d", phaseRemoved)
	if got := drv.files(); got != "a.gguf b.gguf enc.gguf" {
		t.Errorf("files: %s", got)
	}

	// Removing a keeps the shared encoder.
	h.r.Remove(&modelboxv1.Remove{Revision: 7, DeploymentId: "a"})
	h.waitPhase("a", phaseRemoved)
	if got := drv.files(); got != "b.gguf enc.gguf" {
		t.Errorf("files after removing a: %s", got)
	}
	// A single missing file is noticed.
	drv.mu.Lock()
	delete(drv.installed, "text_encoders/enc.gguf")
	drv.mu.Unlock()
	h.r.VerifyNow()
	for end := time.Now().Add(5 * time.Second); drv.ensureCount("text_encoders/enc.gguf") < 3 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if got := drv.files(); got != "b.gguf enc.gguf" {
		t.Errorf("files after verifying: %s", got)
	}
	h.r.Remove(&modelboxv1.Remove{Revision: 8, DeploymentId: "b"})
	h.waitPhase("b", phaseRemoved)
	if got := drv.files(); got != "" {
		t.Errorf("files at the end: %s", got)
	}
}
