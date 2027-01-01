package node

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

type recHarness struct {
	t     *testing.T
	r     *Reconciler
	drv   *fakeDriver
	store *StateStore
	last  map[string]*modelboxv1.DeploymentStatus
	seen  []*modelboxv1.DeploymentStatus
}

func newRecHarness(t *testing.T, dir string, ceilings *modelboxv1.Limits) *recHarness {
	t.Helper()
	drv := newFakeDriver("fake")
	return startRec(t, dir, drv, ceilings)
}

func startRec(t *testing.T, dir string, drv *fakeDriver, ceilings *modelboxv1.Limits) *recHarness {
	h := startRecDriver(t, dir, drv, ceilings)
	h.drv = drv
	return h
}

func startRecDriver(t *testing.T, dir string, drv drivers.Driver, ceilings *modelboxv1.Limits) *recHarness {
	t.Helper()
	store := NewStateStore(dir)
	r := NewReconciler(ReconcilerOptions{
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Drivers:  map[string]drivers.Driver{"fake": drv},
		Store:    store,
		Ceilings: ceilings,
		Backoff:  func(int) time.Duration { return 20 * time.Millisecond },
	})
	ctx, cancel := context.WithCancel(context.Background())
	if err := r.Start(ctx, "node-1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); r.Stop() })
	return &recHarness{t: t, r: r, store: store, last: map[string]*modelboxv1.DeploymentStatus{}}
}

// waitPhase drains updates until deployment id reaches phase.
func (h *recHarness) waitPhase(id string, phase modelboxv1.DeploymentPhase) *modelboxv1.DeploymentStatus {
	h.t.Helper()
	return h.waitFor(id, phase, 0)
}

// waitFor waits for phase and (if rev > 0) deployment revision rev.
func (h *recHarness) waitFor(id string, phase modelboxv1.DeploymentPhase, rev uint64) *modelboxv1.DeploymentStatus {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		if st, ok := h.last[id]; ok && st.GetPhase() == phase && (rev == 0 || st.GetRevision() == rev) {
			return st
		}
		select {
		case <-h.r.Updates():
			for _, st := range h.r.TakeUpdates() {
				h.last[st.GetDeploymentId()] = st
				h.seen = append(h.seen, st)
			}
		case <-deadline:
			h.t.Fatalf("deployment %s did not reach %v; last = %v", id, phase, h.last[id])
		}
	}
}

func (h *recHarness) sawPhase(id string, phase modelboxv1.DeploymentPhase) bool {
	for _, st := range h.seen {
		if st.GetDeploymentId() == id && st.GetPhase() == phase {
			return true
		}
	}
	return false
}

func TestReconcilerWelcomeEnsureAndRemove(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.r.Welcome(&modelboxv1.Welcome{Revision: 5, Deployments: []*modelboxv1.Deployment{fakeDep("a", "m1", 1, 0), fakeDep("b", "m1", 1, 0)}})
	h.waitPhase("a", phaseReady)
	h.waitPhase("b", phaseReady)
	// (PULLING may be coalesced away for instant pulls; it is covered by
	// TestReconcilerModelChangeCancelsAndCollectsOld.)
	if spec, ready, ok := h.r.Lookup("a"); !ok || !ready || spec.GetId() != "a" {
		t.Fatalf("lookup a = %v %v %v", spec, ready, ok)
	}
	// Remove a: model still used by b -> not deleted.
	h.r.Remove(&modelboxv1.Remove{Revision: 6, DeploymentId: "a"})
	h.waitPhase("a", phaseRemoved)
	if len(h.drv.removed()) != 0 {
		t.Fatalf("shared model removed: %v", h.drv.removed())
	}
	if _, _, ok := h.r.Lookup("a"); ok {
		t.Fatal("removed deployment still resolvable")
	}
	// Remove b: last reference -> deleted.
	h.r.Remove(&modelboxv1.Remove{Revision: 7, DeploymentId: "b"})
	h.waitPhase("b", phaseRemoved)
	if got := h.drv.removed(); len(got) != 1 || got[0] != "m1" {
		t.Fatalf("removes = %v", got)
	}
	// Unknown id -> REMOVED reply.
	h.r.Remove(&modelboxv1.Remove{Revision: 8, DeploymentId: "zzz"})
	h.waitPhase("zzz", phaseRemoved)
	if h.r.Revision() != 8 {
		t.Fatalf("revision = %d", h.r.Revision())
	}
}

func TestReconcilerStaleMessagesIgnored(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.r.Welcome(&modelboxv1.Welcome{Revision: 10})
	h.r.Apply(&modelboxv1.Apply{Revision: 9, Deployment: fakeDep("old", "m", 1, 0)})
	if _, _, ok := h.r.Lookup("old"); ok {
		t.Fatal("stale apply processed")
	}
	h.r.Apply(&modelboxv1.Apply{Revision: 11, Deployment: fakeDep("a", "m", 3, 0)})
	h.waitPhase("a", phaseReady)
	// Older per-deployment revision is ignored.
	h.r.Apply(&modelboxv1.Apply{Revision: 12, Deployment: fakeDep("a", "other", 2, 0)})
	if spec, _, _ := h.r.Lookup("a"); drivers.ModelKey(spec) != "m" {
		t.Fatal("older deployment revision applied")
	}
	h.r.Remove(&modelboxv1.Remove{Revision: 5, DeploymentId: "a"})
	if _, _, ok := h.r.Lookup("a"); !ok {
		t.Fatal("stale remove processed")
	}
}

func TestReconcilerWelcomeRemovesUnlisted(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.r.Welcome(&modelboxv1.Welcome{Revision: 1, Deployments: []*modelboxv1.Deployment{fakeDep("a", "m1", 1, 0), fakeDep("b", "m2", 1, 0)}})
	h.waitPhase("a", phaseReady)
	h.waitPhase("b", phaseReady)
	h.r.Welcome(&modelboxv1.Welcome{Revision: 2, Deployments: []*modelboxv1.Deployment{fakeDep("a", "m1", 1, 0)}})
	h.waitPhase("b", phaseRemoved)
	if h.drv.has("m2") || !h.drv.has("m1") {
		t.Fatal("wrong model removed")
	}
}

func TestReconcilerRetriesTransientFailures(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.drv.fail["m1"] = errTransient
	h.drv.failTimes["m1"] = 2
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: fakeDep("a", "m1", 1, 0)})
	h.waitPhase("a", phaseReady)
	if !h.sawPhase("a", phaseFailed) {
		t.Error("FAILED not reported between retries")
	}
	if n := h.drv.ensureCount("m1"); n != 3 {
		t.Fatalf("ensure calls = %d, want 3", n)
	}
}

func TestReconcilerPermanentFailureNotRetried(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.drv.fail["m1"] = &permErr{"digest mismatch"}
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: fakeDep("a", "m1", 1, 0)})
	st := h.waitPhase("a", phaseFailed)
	if st.GetMessage() != "digest mismatch" {
		t.Fatalf("message = %q", st.GetMessage())
	}
	time.Sleep(150 * time.Millisecond)
	if n := h.drv.ensureCount("m1"); n != 1 {
		t.Fatalf("permanent failure retried: %d", n)
	}
	// A new spec revision triggers a new attempt.
	delete(h.drv.fail, "m1")
	h.r.Apply(&modelboxv1.Apply{Revision: 2, Deployment: fakeDep("a", "m1", 2, 0)})
	h.waitFor("a", phaseReady, 2)
}

func TestReconcilerDiskBudget(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), &modelboxv1.Limits{MaxDiskBytes: 1000})
	h.r.Welcome(&modelboxv1.Welcome{Revision: 1, Limits: &modelboxv1.Limits{MaxDiskBytes: 500}, Deployments: []*modelboxv1.Deployment{fakeDep("a", "m1", 1, 400)}})
	h.waitPhase("a", phaseReady)
	// Same model shares the reservation.
	h.r.Apply(&modelboxv1.Apply{Revision: 2, Deployment: fakeDep("a2", "m1", 1, 400)})
	h.waitPhase("a2", phaseReady)
	h.r.Apply(&modelboxv1.Apply{Revision: 3, Deployment: fakeDep("b", "m2", 1, 200)})
	st := h.waitPhase("b", phaseFailed)
	if h.drv.ensureCount("m2") != 0 {
		t.Fatal("over-budget model was pulled")
	}
	t.Log(st.GetMessage())
	// Raising the limit re-admits it.
	h.r.SetLimits(&modelboxv1.Limits{MaxDiskBytes: 800})
	h.waitPhase("b", phaseReady)
}

func TestReconcilerModelChangeCancelsAndCollectsOld(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: fakeDep("a", "m1", 1, 0)})
	h.waitPhase("a", phaseReady)
	// Block the pull of m2, then switch to m3 while it is running.
	h.drv.mu.Lock()
	h.drv.block["m2"] = make(chan struct{})
	h.drv.mu.Unlock()
	h.r.Apply(&modelboxv1.Apply{Revision: 2, Deployment: fakeDep("a", "m2", 2, 0)})
	h.waitPhase("a", phasePulling)
	h.r.Apply(&modelboxv1.Apply{Revision: 3, Deployment: fakeDep("a", "m3", 3, 0)})
	st := h.waitFor("a", phaseReady, 3)
	if st.GetRevision() != 3 {
		t.Fatalf("ready for revision %d", st.GetRevision())
	}
	if h.drv.has("m2") {
		t.Fatal("cancelled pull completed")
	}
	if h.drv.has("m1") {
		t.Fatal("replaced model m1 not garbage-collected")
	}
	if !h.drv.has("m3") {
		t.Fatal("m3 missing")
	}
}

func TestReconcilerConflictingFiles(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	file := func(id, sha string) *modelboxv1.Deployment {
		return &modelboxv1.Deployment{Id: id, Driver: "fake", Revision: 1, ModelRef: &modelboxv1.ModelRef{Ref: &modelboxv1.ModelRef_File{
			File: &modelboxv1.FileModel{Url: "https://huggingface.co/x/f.bin", Sha256: sha, Filename: "f.bin"}}}}
	}
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: file("a", "aa")})
	h.waitPhase("a", phaseReady)
	h.r.Apply(&modelboxv1.Apply{Revision: 2, Deployment: file("b", "bb")})
	st := h.waitPhase("b", phaseFailed)
	if h.drv.ensureCount("f.bin") != 1 {
		t.Fatalf("conflicting file ensured: %s", st.GetMessage())
	}
}

func TestReconcilerUnknownDriver(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	d := fakeDep("a", "m", 1, 0)
	d.Driver = "vllm"
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: d})
	st := h.waitPhase("a", phaseFailed)
	if st.GetMessage() == "" {
		t.Fatal("no message")
	}
}

func TestReconcilerPersistsAndResumes(t *testing.T) {
	dir := t.TempDir()
	drv := newFakeDriver("fake")
	store := NewStateStore(dir)
	r := NewReconciler(ReconcilerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Drivers: map[string]drivers.Driver{"fake": drv}, Store: store})
	ctx, cancel := context.WithCancel(context.Background())
	if err := r.Start(ctx, "node-1"); err != nil {
		t.Fatal(err)
	}
	r.Welcome(&modelboxv1.Welcome{Revision: 42, Limits: &modelboxv1.Limits{MaxDiskBytes: 99}, Deployments: []*modelboxv1.Deployment{fakeDep("a", "m1", 7, 0)}})
	h := &recHarness{t: t, r: r, last: map[string]*modelboxv1.DeploymentStatus{}}
	h.waitPhase("a", phaseReady)
	cancel()
	r.Stop()

	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 42 || st.NodeID != "node-1" || st.Limits.GetMaxDiskBytes() != 99 || st.Deployments["a"].Installed == nil {
		t.Fatalf("persisted state = %+v", st)
	}
	// Restart: READY again without re-download (fake reports installed).
	h2 := startRec(t, dir, drv, nil)
	h2.waitPhase("a", phaseReady)
	if h2.r.Revision() != 42 {
		t.Fatalf("revision after restart = %d", h2.r.Revision())
	}
	statuses, rev := h2.r.Snapshot()
	if rev != 42 || len(statuses) != 1 || statuses[0].GetRevision() != 7 {
		t.Fatalf("snapshot = %v %d", statuses, rev)
	}
}

func TestReconcilerResetsRevisionForNewIdentity(t *testing.T) {
	dir := t.TempDir()
	NewStateStore(dir).Save(&State{NodeID: "other-node", Revision: 9, Deployments: map[string]*PersistedDeployment{}})
	h := newRecHarness(t, dir, nil)
	if h.r.Revision() != 0 {
		t.Fatalf("revision = %d", h.r.Revision())
	}
}

func TestReconcilerVerifyRepullsMissingModel(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: fakeDep("a", "m1", 1, 0)})
	h.waitPhase("a", phaseReady)
	h.drv.mu.Lock()
	delete(h.drv.installed, "m1")
	h.drv.mu.Unlock()
	h.r.VerifyNow()
	h.waitPhase("a", phasePending)
	h.waitPhase("a", phaseReady)
	if h.drv.ensureCount("m1") != 2 || !h.drv.has("m1") {
		t.Fatal("model not re-pulled")
	}
}

func TestReconcilerReapplyDuringRemove(t *testing.T) {
	h := newRecHarness(t, t.TempDir(), nil)
	h.r.Apply(&modelboxv1.Apply{Revision: 1, Deployment: fakeDep("a", "m1", 1, 0)})
	h.waitPhase("a", phaseReady)
	h.r.Remove(&modelboxv1.Remove{Revision: 2, DeploymentId: "a"})
	h.r.Apply(&modelboxv1.Apply{Revision: 3, Deployment: fakeDep("a", "m1", 2, 0)})
	st := h.waitFor("a", phaseReady, 2)
	if st.GetRevision() != 2 || !h.drv.has("m1") {
		t.Fatalf("status %v, installed %v", st, h.drv.has("m1"))
	}
}
