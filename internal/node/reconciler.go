package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/ollama"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// Phase aliases for brevity.
const (
	phasePending  = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_PENDING
	phasePulling  = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_PULLING
	phaseReady    = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY
	phaseFailed   = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_FAILED
	phaseRemoving = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVING
	phaseRemoved  = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVED
)

const (
	// progressReportInterval throttles PULLING progress updates per deployment.
	progressReportInterval = time.Second
	retryBase              = 5 * time.Second
	retryMax               = 5 * time.Minute
	// verifyInterval is how often READY deployments are checked against
	// the drivers' model lists (re-pull if a model vanished).
	verifyInterval = 5 * time.Minute
)

// isPermanent reports whether err is marked as not worth retrying (driver
// errors implement Permanent() bool).
func isPermanent(err error) bool {
	var p interface{ Permanent() bool }
	return errors.As(err, &p) && p.Permanent()
}

// modelKey identifies the installed artifact for reference counting:
// driver name + normalized model name / file name. "" if d has no model.
func modelKey(d *modelboxv1.Deployment) string {
	k := drivers.ModelKey(d)
	if k == "" {
		return ""
	}
	if d.GetModelRef().GetOllama() != nil {
		k = ollama.NormalizeName(k)
	}
	return d.GetDriver() + "\x00" + k
}

// artifactKeys identifies everything stored on the node for d: the modelKey,
// or the files of a model that consists of several. They are counted and
// removed individually because models share files (e.g. text encoders).
func artifactKeys(d *modelboxv1.Deployment) []string {
	if d.GetModelRef().GetFiles() == nil {
		if k := modelKey(d); k != "" {
			return []string{k}
		}
		return nil
	}
	keys := drivers.ArtifactKeys(d)
	for i, k := range keys {
		keys[i] = d.GetDriver() + "\x00" + k
	}
	return keys
}

// sharesArtifact reports whether a and b store something in common.
func sharesArtifact(a, b *modelboxv1.Deployment) bool {
	bk := artifactKeys(b)
	return slices.ContainsFunc(artifactKeys(a), func(k string) bool { return slices.Contains(bk, k) })
}

// refsConflict returns the name of an artifact of which two deployments
// demand different contents (different file hash / both set ollama digests
// that differ), "" if there is none.
func refsConflict(a, b *modelboxv1.Deployment) string {
	if a.GetDriver() != b.GetDriver() {
		return ""
	}
	if sa, sb := a.GetModelRef().GetFiles(), b.GetModelRef().GetFiles(); sa != nil && sb != nil {
		sums := map[string]string{}
		for _, f := range sa.GetFiles() {
			sums[drivers.SDCPPFile(f)] = f.GetSha256()
		}
		for _, f := range sb.GetFiles() {
			if s, ok := sums[drivers.SDCPPFile(f)]; ok && s != f.GetSha256() {
				return f.GetFilename()
			}
		}
		return ""
	}
	if modelKey(a) != modelKey(b) {
		return ""
	}
	conflict := false
	if fa, fb := a.GetModelRef().GetFile(), b.GetModelRef().GetFile(); fa != nil && fb != nil {
		conflict = fa.GetSha256() != fb.GetSha256()
	}
	oa, ob := a.GetModelRef().GetOllama(), b.GetModelRef().GetOllama()
	if oa != nil && ob != nil && oa.GetDigest() != "" && ob.GetDigest() != "" {
		conflict = ollama.NormalizeDigest(oa.GetDigest()) != ollama.NormalizeDigest(ob.GetDigest())
	}
	if conflict {
		return drivers.ModelKey(a)
	}
	return ""
}

// diskNeeds returns the disk space reserved for d per artifact. The
// requirement covers the model as a whole unless the sizes of all its files
// are known.
func diskNeeds(d *modelboxv1.Deployment) map[string]int64 {
	whole := map[string]int64{modelKey(d): d.GetRequirements().GetDiskBytes()}
	files := d.GetModelRef().GetFiles().GetFiles()
	if len(files) == 0 {
		return whole
	}
	out := map[string]int64{}
	for i, k := range artifactKeys(d) {
		n := files[i].GetSizeBytes()
		if n <= 0 {
			return whole
		}
		out[k] = n
	}
	return out
}

type failKind int

const (
	failNone failKind = iota
	failTransient
	failPermanent
	failBudget // re-evaluated when limits change
)

// managed is the reconciler's view of one deployment.
type managed struct {
	id        string
	spec      *modelboxv1.Deployment // desired; replaced, never mutated
	installed *modelboxv1.Deployment // last spec ensured successfully
	removing  bool
	gen       uint64 // bumped on every desired change

	// status
	phase           modelboxv1.DeploymentPhase
	progress, total int64
	message         string
	lastProgress    time.Time

	ensuredGen uint64 // gen whose Ensure succeeded (0 = never)
	admitted   bool   // passed disk admission; counts against the budget
	failures   int
	fail       failKind
	failGen    uint64
	retryAt    time.Time

	kick     chan struct{}
	opCancel context.CancelFunc
	opKeys   []string // artifact keys of the running Ensure
	dirty    bool
	done     bool
}

// Reconciler makes the drivers match the desired deployments. Each
// deployment has its own worker goroutine; status changes are collected as
// "dirty" entries the control session drains with TakeUpdates (no update is
// lost while disconnected; Hello carries the full state).
type Reconciler struct {
	log      *slog.Logger
	drivers  map[string]drivers.Driver
	store    *StateStore
	ceilings *modelboxv1.Limits
	// diskFree returns free bytes of the model file system (0 = unknown).
	diskFree func() int64
	// backoff computes the retry delay after n consecutive failures.
	backoff func(n int) time.Duration

	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	nodeID   string
	revision uint64
	limits   *modelboxv1.Limits
	deps     map[string]*managed
	removed  []*modelboxv1.DeploymentStatus // REMOVED replies not yet sent
	notify   chan struct{}
}

// ReconcilerOptions configure NewReconciler.
type ReconcilerOptions struct {
	Logger   *slog.Logger
	Drivers  map[string]drivers.Driver
	Store    *StateStore
	Ceilings *modelboxv1.Limits
	DiskFree func() int64
	Backoff  func(n int) time.Duration
}

// NewReconciler creates a reconciler; call Start to load state and run.
func NewReconciler(o ReconcilerOptions) *Reconciler {
	r := &Reconciler{
		log: o.Logger, drivers: o.Drivers, store: o.Store, ceilings: o.Ceilings,
		diskFree: o.DiskFree, backoff: o.Backoff,
		deps:   map[string]*managed{},
		notify: make(chan struct{}, 1),
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	if r.backoff == nil {
		r.backoff = defaultBackoff
	}
	if r.ceilings == nil {
		r.ceilings = &modelboxv1.Limits{}
	}
	return r
}

func defaultBackoff(n int) time.Duration {
	d := retryBase
	for i := 1; i < n && d < retryMax; i++ {
		d *= 2
	}
	d = min(d, retryMax)
	// ±20% jitter
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

// Start loads the persisted state (for node nodeID; a different stored node
// id resets the revision) and starts the workers.
func (r *Reconciler) Start(ctx context.Context, nodeID string) error {
	st, err := r.store.Load()
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ctx, r.cancel = context.WithCancel(ctx)
	r.nodeID = nodeID
	r.revision = st.Revision
	r.limits = st.Limits
	if st.NodeID != "" && st.NodeID != nodeID {
		r.log.Warn("state belongs to a different node identity (re-enrolled); resetting revision", "old", st.NodeID, "new", nodeID)
		r.revision = 0
	}
	for id, pd := range st.Deployments {
		m := r.newManagedLocked(id, pd.Spec)
		m.installed = pd.Installed
		m.removing = pd.Removing
		if m.removing {
			m.phase = phaseRemoving
		}
	}
	r.persistLocked()
	for _, m := range r.deps {
		r.startWorkerLocked(m)
	}
	r.wg.Add(1)
	go r.verifier()
	return nil
}

// Stop cancels running operations and waits for the workers.
func (r *Reconciler) Stop() {
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	r.wg.Wait()
}

func (r *Reconciler) newManagedLocked(id string, spec *modelboxv1.Deployment) *managed {
	m := &managed{id: id, spec: spec, gen: 1, phase: phasePending, kick: make(chan struct{}, 1)}
	r.deps[id] = m
	return m
}

func (r *Reconciler) startWorkerLocked(m *managed) {
	r.wg.Add(1)
	go r.worker(m)
	kickLocked(m)
}

func kickLocked(m *managed) {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// ---------------------------------------------------------------------------
// Control-plane input
// ---------------------------------------------------------------------------

// Revision returns the last processed revision.
func (r *Reconciler) Revision() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.revision
}

// Limits returns the effective limits (nil if never set).
func (r *Reconciler) Limits() *modelboxv1.Limits {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.limits == nil {
		return nil
	}
	return proto.Clone(r.limits).(*modelboxv1.Limits)
}

// Welcome replaces the desired state: deployments not listed are removed.
func (r *Reconciler) Welcome(w *modelboxv1.Welcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if w.GetRevision() < r.revision {
		r.log.Warn("welcome revision is older than the stored one; accepting it as authoritative", "welcome", w.GetRevision(), "stored", r.revision)
	}
	r.revision = w.GetRevision()
	if w.GetLimits() != nil {
		r.setLimitsLocked(w.GetLimits())
	}
	desired := map[string]bool{}
	for _, d := range w.GetDeployments() {
		if err := validateSpec(d); err != nil {
			r.log.Warn("ignoring invalid deployment in welcome", "err", err)
			continue
		}
		desired[d.GetId()] = true
		r.applyLocked(d, true)
	}
	for id, m := range r.deps {
		if !desired[id] && !m.removing {
			r.removeLocked(m)
		}
	}
	r.persistLocked()
}

// Apply creates or updates one deployment. Messages with a revision older
// than the last processed one are ignored.
func (r *Reconciler) Apply(a *modelboxv1.Apply) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a.GetRevision() < r.revision {
		r.log.Info("ignoring stale apply", "revision", a.GetRevision(), "current", r.revision)
		return
	}
	r.revision = a.GetRevision()
	if err := validateSpec(a.GetDeployment()); err != nil {
		r.log.Warn("ignoring invalid apply", "err", err)
		r.persistLocked()
		return
	}
	r.applyLocked(a.GetDeployment(), false)
	r.persistLocked()
}

// Remove removes one deployment; an unknown id is answered with REMOVED.
func (r *Reconciler) Remove(m *modelboxv1.Remove) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m.GetRevision() < r.revision {
		r.log.Info("ignoring stale remove", "revision", m.GetRevision(), "current", r.revision)
		return
	}
	r.revision = m.GetRevision()
	if d, ok := r.deps[m.GetDeploymentId()]; ok {
		if !d.removing {
			r.removeLocked(d)
		}
	} else {
		r.removed = append(r.removed, &modelboxv1.DeploymentStatus{DeploymentId: m.GetDeploymentId(), Phase: phaseRemoved, Message: "unknown deployment"})
		r.signalLocked()
	}
	r.persistLocked()
}

// SetLimits stores new effective limits and re-evaluates deployments that
// failed admission.
func (r *Reconciler) SetLimits(l *modelboxv1.Limits) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setLimitsLocked(l)
	r.persistLocked()
}

func (r *Reconciler) setLimitsLocked(l *modelboxv1.Limits) {
	r.limits = proto.Clone(l).(*modelboxv1.Limits)
	for _, m := range r.deps {
		if m.fail == failBudget {
			m.fail = failNone
			m.retryAt = time.Time{}
			kickLocked(m)
		}
	}
}

func validateSpec(d *modelboxv1.Deployment) error {
	if d == nil || d.GetId() == "" || len(d.GetId()) > 128 {
		return errors.New("deployment without valid id")
	}
	if d.GetDriver() == "" {
		return fmt.Errorf("deployment %s without driver", d.GetId())
	}
	if d.GetModelRef().GetRef() == nil {
		return fmt.Errorf("deployment %s without model_ref", d.GetId())
	}
	return nil
}

func (r *Reconciler) applyLocked(spec *modelboxv1.Deployment, fromWelcome bool) {
	spec = cloneDep(spec)
	m, ok := r.deps[spec.GetId()]
	if !ok {
		m = r.newManagedLocked(spec.GetId(), spec)
		r.markDirtyLocked(m)
		if r.ctx != nil {
			r.startWorkerLocked(m)
		}
		return
	}
	if !m.removing && spec.GetRevision() < m.spec.GetRevision() {
		r.log.Info("ignoring older deployment revision", "deployment", m.id, "revision", spec.GetRevision(), "current", m.spec.GetRevision())
		return
	}
	if !m.removing && proto.Equal(spec, m.spec) {
		if !fromWelcome {
			r.markDirtyLocked(m) // re-report current status
		}
		return
	}
	keyChanged := modelKey(spec) != modelKey(m.spec)
	m.spec = spec
	m.gen++
	if m.removing || (keyChanged && m.opCancel != nil) {
		// Cancel a running remove / a pull of the old model.
		if m.opCancel != nil {
			m.opCancel()
		}
	}
	m.removing = false
	m.failures, m.fail, m.retryAt = 0, failNone, time.Time{}
	if keyChanged {
		m.admitted = false
	}
	if m.phase != phaseReady || keyChanged {
		m.phase, m.progress, m.total, m.message = phasePending, 0, 0, ""
	}
	r.markDirtyLocked(m)
	kickLocked(m)
}

func (r *Reconciler) removeLocked(m *managed) {
	m.removing = true
	m.gen++
	if m.opCancel != nil {
		m.opCancel()
	}
	m.phase, m.progress, m.total, m.message = phaseRemoving, 0, 0, ""
	m.failures, m.retryAt = 0, time.Time{}
	r.markDirtyLocked(m)
	kickLocked(m)
}

// ---------------------------------------------------------------------------
// Output: statuses
// ---------------------------------------------------------------------------

func (r *Reconciler) statusLocked(m *managed) *modelboxv1.DeploymentStatus {
	return &modelboxv1.DeploymentStatus{
		DeploymentId:  m.id,
		Phase:         m.phase,
		ProgressBytes: m.progress,
		TotalBytes:    m.total,
		Message:       m.message,
		Revision:      m.spec.GetRevision(),
	}
}

func (r *Reconciler) markDirtyLocked(m *managed) {
	m.dirty = true
	r.signalLocked()
}

func (r *Reconciler) signalLocked() {
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

// Updates is signalled when TakeUpdates has something to return.
func (r *Reconciler) Updates() <-chan struct{} { return r.notify }

// TakeUpdates returns pending REMOVED replies and the current status of every
// changed deployment, and clears them.
func (r *Reconciler) TakeUpdates() []*modelboxv1.DeploymentStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Removals first: a deployment that was applied again since then must not
	// end up as removed.
	out := r.removed
	r.removed = nil
	for _, m := range r.sortedLocked() {
		if m.dirty {
			m.dirty = false
			out = append(out, r.statusLocked(m))
		}
	}
	return out
}

// Snapshot returns the status of every managed deployment (for Hello) and
// clears dirty flags; pending REMOVED replies stay queued (signalled) so
// they are sent right after Hello.
func (r *Reconciler) Snapshot() (statuses []*modelboxv1.DeploymentStatus, revision uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.sortedLocked() {
		m.dirty = false
		statuses = append(statuses, r.statusLocked(m))
	}
	if len(r.removed) > 0 {
		r.signalLocked()
	}
	return statuses, r.revision
}

func (r *Reconciler) sortedLocked() []*managed {
	out := make([]*managed, 0, len(r.deps))
	for _, m := range r.deps {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// Lookup returns the deployment spec for the inference proxy and whether it
// is ready to serve.
func (r *Reconciler) Lookup(id string) (*modelboxv1.Deployment, bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.deps[id]
	if !ok || m.removing {
		return nil, false, false
	}
	return m.spec, m.phase == phaseReady, true
}

// ManagedModels returns, per driver, what managed deployments store on the
// node (names as in the driver's List, ollama names normalized).
func (r *Reconciler) ManagedModels() map[string]map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]map[string]bool{}
	for _, m := range r.deps {
		for _, d := range []*modelboxv1.Deployment{m.spec, m.installed} {
			for _, k := range artifactKeys(d) {
				drv, name, _ := strings.Cut(k, "\x00")
				if out[drv] == nil {
					out[drv] = map[string]bool{}
				}
				out[drv][name] = true
			}
		}
	}
	return out
}

func (r *Reconciler) persistLocked() {
	st := &State{NodeID: r.nodeID, Revision: r.revision, Limits: r.limits, Deployments: map[string]*PersistedDeployment{}}
	for id, m := range r.deps {
		st.Deployments[id] = &PersistedDeployment{Spec: m.spec, Installed: m.installed, Removing: m.removing}
	}
	if err := r.store.Save(st); err != nil {
		r.log.Error("cannot persist state", "err", err)
	}
}

// ---------------------------------------------------------------------------
// Worker
// ---------------------------------------------------------------------------

func (r *Reconciler) worker(m *managed) {
	defer r.wg.Done()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		wait, exit := r.step(m)
		if exit {
			return
		}
		if wait > 0 {
			timer.Reset(wait)
		}
		select {
		case <-r.ctx.Done():
			return
		case <-m.kick:
		case <-timer.C:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}
}

// step performs at most one operation for m. It returns how long to wait
// before the next step (0 = until kicked) and whether the worker is done.
func (r *Reconciler) step(m *managed) (time.Duration, bool) {
	r.mu.Lock()
	if r.ctx.Err() != nil {
		r.mu.Unlock()
		return 0, true
	}
	if m.removing {
		return r.stepRemove(m) // unlocks
	}
	if m.ensuredGen == m.gen {
		r.mu.Unlock()
		return 0, false
	}
	if m.fail != failNone && m.fail != failTransient && m.failGen == m.gen {
		r.mu.Unlock()
		return 0, false // wait for a new spec / limits
	}
	if d := time.Until(m.retryAt); d > 0 {
		r.mu.Unlock()
		return d, false
	}
	return r.stepEnsure(m) // unlocks
}

func (r *Reconciler) failLocked(m *managed, kind failKind, err error) time.Duration {
	m.failures++
	m.fail = kind
	m.failGen = m.gen
	m.phase = phaseFailed
	m.message = err.Error()
	m.progress, m.total = 0, 0
	r.markDirtyLocked(m)
	if kind == failTransient {
		d := r.backoff(m.failures)
		m.retryAt = time.Now().Add(d)
		r.log.Warn("deployment failed; will retry", "deployment", m.id, "slug", m.spec.GetSlug(), "attempt", m.failures, "retry_in", d.Round(time.Second), "err", err)
		return d
	}
	r.log.Error("deployment failed", "deployment", m.id, "slug", m.spec.GetSlug(), "err", err)
	return 0
}

// stepEnsure runs admission and driver.Ensure. Called with r.mu held.
func (r *Reconciler) stepEnsure(m *managed) (time.Duration, bool) {
	spec, gen := m.spec, m.gen
	drv, ok := r.drivers[spec.GetDriver()]
	if !ok {
		d := r.failLocked(m, failPermanent, fmt.Errorf("driver %q is not enabled on this node", spec.GetDriver()))
		r.mu.Unlock()
		return d, false
	}
	key := modelKey(spec)
	for _, o := range r.deps {
		if o != m && o.removing && o.opCancel != nil && (sharesArtifact(o.spec, spec) || sharesArtifact(o.installed, spec)) {
			// Another deployment is deleting this model right now; pull
			// afterwards so the delete cannot undo our pull.
			r.mu.Unlock()
			return time.Second, false
		}
	}
	for _, o := range r.deps {
		if o == m || o.removing {
			continue
		}
		if name := refsConflict(o.spec, spec); name != "" {
			d := r.failLocked(m, failPermanent, fmt.Errorf("model %s conflicts with deployment %s (same name, different checksum)", name, o.id))
			r.mu.Unlock()
			return d, false
		}
	}
	if !m.admitted {
		if err := r.admitLocked(m, drv); err != nil {
			kind := failBudget
			if !isPermanent(err) {
				kind = failTransient
			}
			d := r.failLocked(m, kind, err)
			r.mu.Unlock()
			return d, false
		}
		m.admitted = true
	}
	ctx, cancel := context.WithCancel(r.ctx)
	m.opCancel, m.opKeys = cancel, artifactKeys(spec)
	if m.phase != phaseReady {
		m.phase, m.progress, m.total, m.message = phasePulling, 0, 0, ""
		r.markDirtyLocked(m)
	}
	r.mu.Unlock()

	r.log.Info("ensuring model", "deployment", m.id, "slug", spec.GetSlug(), "driver", spec.GetDriver(), "model", drivers.ModelKey(spec))
	start := time.Now()
	err := drv.Ensure(ctx, spec, func(done, total int64) { r.progress(m, gen, done, total) })
	cancel()

	r.mu.Lock()
	m.opCancel = nil
	if err == nil {
		old := m.installed
		m.installed = spec
		r.persistLocked()
		if old != nil && modelKey(old) != key {
			r.mu.Unlock()
			r.gcModel(old, m)
			r.mu.Lock()
		}
	}
	if m.gen != gen || r.ctx.Err() != nil {
		// Spec changed or shutting down: result is stale; re-evaluate.
		r.mu.Unlock()
		return 0, r.ctx.Err() != nil
	}
	if err != nil {
		kind := failTransient
		if isPermanent(err) {
			kind = failPermanent
		}
		d := r.failLocked(m, kind, err)
		r.mu.Unlock()
		return d, false
	}
	m.ensuredGen = gen
	m.failures, m.fail, m.retryAt = 0, failNone, time.Time{}
	m.phase, m.message = phaseReady, ""
	m.progress = m.total
	r.markDirtyLocked(m)
	r.mu.Unlock()
	r.log.Info("deployment ready", "deployment", m.id, "slug", spec.GetSlug(), "took", time.Since(start).Round(time.Millisecond))
	return 0, false
}

// progress records download progress, throttled per deployment.
func (r *Reconciler) progress(m *managed, gen uint64, done, total int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m.gen != gen || m.phase != phasePulling {
		return
	}
	m.progress, m.total = done, total
	if time.Since(m.lastProgress) >= progressReportInterval || (total > 0 && done >= total) {
		m.lastProgress = time.Now()
		r.markDirtyLocked(m)
	}
}

// admitLocked checks the disk budget (effective limit, else ceiling) and
// free disk space for a model that is not installed yet.
func (r *Reconciler) admitLocked(m *managed, drv drivers.Driver) error {
	budget := r.limits.GetMaxDiskBytes()
	if budget == 0 {
		budget = r.ceilings.GetMaxDiskBytes()
	}
	// Sum the reservations of the other admitted deployments; what several
	// models share counts once.
	reserved := map[string]int64{}
	for _, o := range r.deps {
		if o == m || o.removing || !o.admitted {
			continue
		}
		for k, n := range diskNeeds(o.spec) {
			reserved[k] = max(reserved[k], n)
		}
	}
	var need, used int64
	shared := true
	for k, n := range diskNeeds(m.spec) {
		if _, ok := reserved[k]; !ok {
			need += n
			shared = false
		}
	}
	if shared {
		return nil // already counted
	}
	for _, n := range reserved {
		used += n
	}
	if budget > 0 && used+need > budget {
		return &budgetError{fmt.Errorf("disk budget exceeded: needs %s, %s of %s reserved", fmtBytes(need), fmtBytes(used), fmtBytes(budget))}
	}
	if r.diskFree != nil && need > 0 {
		if free := r.diskFree(); free > 0 && need > free {
			// Maybe the model is already installed (then it needs no space).
			r.mu.Unlock()
			installed := r.isInstalled(drv, m.spec)
			r.mu.Lock()
			if !installed {
				return fmt.Errorf("insufficient free disk space: needs %s, %s free", fmtBytes(need), fmtBytes(free))
			}
		}
	}
	return nil
}

type budgetError struct{ error }

func (e *budgetError) Permanent() bool { return true }
func (e *budgetError) Unwrap() error   { return e.error }

func (r *Reconciler) isInstalled(drv drivers.Driver, spec *modelboxv1.Deployment) bool {
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()
	list, err := drv.List(ctx)
	if err != nil {
		return false
	}
	return hasArtifacts(installedKeys(spec.GetDriver(), list), spec)
}

// installedKeys returns the artifact keys of a driver's model list. Keys are
// normalized by reference type; both forms are included.
func installedKeys(driver string, list []drivers.InstalledModel) map[string]bool {
	out := map[string]bool{}
	for _, im := range list {
		out[driver+"\x00"+im.Model] = true
		out[driver+"\x00"+ollama.NormalizeName(im.Model)] = true
	}
	return out
}

func hasArtifacts(present map[string]bool, d *modelboxv1.Deployment) bool {
	return !slices.ContainsFunc(artifactKeys(d), func(k string) bool { return !present[k] })
}

// referencedLocked reports whether any deployment other than except
// references the artifact key (as desired or installed spec).
func (r *Reconciler) referencedLocked(key string, except *managed) bool {
	for _, o := range r.deps {
		if o == except {
			continue
		}
		if !o.removing && (slices.Contains(artifactKeys(o.spec), key) || slices.Contains(artifactKeys(o.installed), key)) {
			return true
		}
		if o.opCancel != nil && slices.Contains(o.opKeys, key) {
			return true // being pulled right now
		}
	}
	return false
}

// unusedLocked returns d reduced to the artifacts nobody but owner references
// and that are not in keep; nil if nothing is left.
func (r *Reconciler) unusedLocked(d *modelboxv1.Deployment, owner *managed, keep []string) *modelboxv1.Deployment {
	used := func(k string) bool { return slices.Contains(keep, k) || r.referencedLocked(k, owner) }
	keys := artifactKeys(d)
	if d.GetModelRef().GetFiles() == nil {
		if len(keys) == 0 || used(keys[0]) {
			return nil
		}
		return d
	}
	d = cloneDep(d)
	set := d.GetModelRef().GetFiles()
	var files []*modelboxv1.FileModel
	for i, f := range set.GetFiles() {
		if !used(keys[i]) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return nil
	}
	set.Files = files
	return d
}

// gcModel removes what was stored for old and is not referenced anymore.
func (r *Reconciler) gcModel(old *modelboxv1.Deployment, owner *managed) {
	r.mu.Lock()
	old = r.unusedLocked(old, owner, artifactKeys(owner.spec))
	if old == nil {
		r.mu.Unlock()
		return
	}
	drv, ok := r.drivers[old.GetDriver()]
	r.mu.Unlock()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
	defer cancel()
	if err := drv.Remove(ctx, old); err != nil {
		r.log.Warn("cannot remove replaced model", "model", drivers.ModelKey(old), "err", err)
		return
	}
	r.log.Info("removed replaced model", "model", drivers.ModelKey(old))
}

// stepRemove deletes the model (if unreferenced) and drops the deployment.
// Called with r.mu held.
func (r *Reconciler) stepRemove(m *managed) (time.Duration, bool) {
	if d := time.Until(m.retryAt); d > 0 {
		r.mu.Unlock()
		return d, false
	}
	gen := m.gen
	if m.phase != phaseRemoving {
		m.phase = phaseRemoving
		r.markDirtyLocked(m)
	}
	// Models to delete: the desired spec's and a different installed one.
	var targets []*modelboxv1.Deployment
	var seen []string
	for _, d := range []*modelboxv1.Deployment{m.spec, m.installed} {
		if d == nil {
			continue
		}
		if u := r.unusedLocked(d, m, seen); u != nil {
			seen = append(seen, artifactKeys(u)...)
			targets = append(targets, u)
		}
	}
	ctx, cancel := context.WithCancel(r.ctx)
	m.opCancel = cancel
	r.mu.Unlock()

	var err error
	for _, t := range targets {
		drv, ok := r.drivers[t.GetDriver()]
		if !ok {
			continue // driver gone: nothing we can delete
		}
		r.log.Info("removing model", "deployment", m.id, "driver", t.GetDriver(), "model", drivers.ModelKey(t))
		if e := drv.Remove(ctx, t); e != nil {
			err = e
			break
		}
	}
	cancel()

	r.mu.Lock()
	m.opCancel = nil
	if m.gen != gen || !m.removing || r.ctx.Err() != nil {
		r.mu.Unlock()
		return 0, r.ctx.Err() != nil
	}
	if err != nil {
		m.failures++
		m.message = "remove failed: " + err.Error()
		d := r.backoff(m.failures)
		m.retryAt = time.Now().Add(d)
		r.markDirtyLocked(m)
		r.mu.Unlock()
		r.log.Warn("remove failed; will retry", "deployment", m.id, "retry_in", d.Round(time.Second), "err", err)
		return d, false
	}
	delete(r.deps, m.id)
	m.done = true
	m.dirty = false
	r.removed = append(r.removed, &modelboxv1.DeploymentStatus{DeploymentId: m.id, Phase: phaseRemoved, Revision: m.spec.GetRevision()})
	r.signalLocked()
	r.persistLocked()
	r.mu.Unlock()
	r.log.Info("deployment removed", "deployment", m.id, "slug", m.spec.GetSlug())
	return 0, true
}

// verifier periodically re-checks READY deployments against the drivers'
// model lists and re-ensures models that disappeared.
func (r *Reconciler) verifier() {
	defer r.wg.Done()
	t := time.NewTicker(verifyInterval)
	defer t.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
			r.VerifyNow()
		}
	}
}

// VerifyNow runs one verification pass.
func (r *Reconciler) VerifyNow() {
	for name, drv := range r.drivers {
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		list, err := drv.List(ctx)
		cancel()
		if err != nil {
			continue // driver unreachable; health is reported separately
		}
		present := installedKeys(name, list)
		r.mu.Lock()
		for _, m := range r.deps {
			if m.removing || m.spec.GetDriver() != name || m.phase != phaseReady || m.opCancel != nil {
				continue
			}
			if !hasArtifacts(present, m.spec) {
				r.log.Warn("model of ready deployment disappeared; re-pulling", "deployment", m.id, "model", drivers.ModelKey(m.spec))
				m.ensuredGen = 0
				m.phase, m.message = phasePending, "model missing on backend; re-pulling"
				r.markDirtyLocked(m)
				kickLocked(m)
			}
		}
		r.mu.Unlock()
	}
}

func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
