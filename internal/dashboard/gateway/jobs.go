package gateway

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/httpx"
	"github.com/finn-freitag/modelbox/internal/imageapi"
)

const (
	// jobTTL is how long a finished job can be fetched.
	jobTTL = 10 * time.Minute
	// maxJobBytes bounds the results kept in memory; the oldest go first.
	maxJobBytes = 128 << 20
	// jobTimeout bounds a background job including the time it waits for a
	// free node. It matches the node agent's default request timeout.
	jobTimeout = 30 * time.Minute
	// maxActiveJobs and maxJobInput bound the jobs that are waiting or
	// running, and the memory of their pictures.
	maxActiveJobs = 200
	maxJobInput   = 128 << 20
)

// Job statuses.
const (
	JobQueued   = "queued"
	JobRunning  = "running"
	JobDone     = "done"
	JobFailed   = "failed"
	JobCanceled = "canceled"
)

// Jobs are image requests that run in the background (Prefer: respond-async).
// They live in memory: a restart of the dashboard loses them.
type Jobs struct {
	mu  sync.Mutex
	all map[string]*imageJob
	now func() time.Time
}

type imageJob struct {
	id, owner string
	model, op string
	status    string
	progress  *imageapi.Progress
	out       *ImageOutput
	err       *apierr.Error
	created   time.Time
	started   time.Time
	finished  time.Time
	input     int // bytes of the pictures in the request
	cancel    context.CancelFunc
}

// NewJobs returns an empty store.
func NewJobs() *Jobs { return &Jobs{all: map[string]*imageJob{}, now: time.Now} }

// expireLocked forgets old results.
func (j *Jobs) expireLocked() {
	var done []*imageJob
	total := 0
	for id, x := range j.all {
		switch {
		case x.finished.IsZero():
		case j.now().Sub(x.finished) > jobTTL:
			delete(j.all, id)
		default:
			done = append(done, x)
			total += x.size()
		}
	}
	slices.SortFunc(done, func(a, b *imageJob) int { return cmp.Compare(a.finished.UnixNano(), b.finished.UnixNano()) })
	for len(done) > 1 && total > maxJobBytes { // the newest one always stays
		total -= done[0].size()
		delete(j.all, done[0].id)
		done = done[1:]
	}
}

func (x *imageJob) size() int {
	n := 0
	if x.out != nil {
		for _, b := range x.out.Images {
			n += len(b)
		}
	}
	return n
}

// start runs f in the background as a new job of owner. finished is called
// afterwards, unless start fails. input is the memory the request takes.
func (j *Jobs) start(ctx context.Context, owner, model, op string, input int, f func(ctx context.Context, progress func(imageapi.Event)) (*ImageOutput, error), finished func(error)) (jobView, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.expireLocked()
	active, total := 0, input
	for _, x := range j.all {
		if x.finished.IsZero() {
			active++
			total += x.input
		}
	}
	if active >= maxActiveJobs || active > 0 && total > maxJobInput {
		e := apierr.New(apierr.RateLimited, "too many background jobs are waiting")
		e.RetryAfter = 30
		return jobView{}, e
	}
	ctx, cancel := context.WithTimeout(ctx, jobTimeout)
	x := &imageJob{id: newID("job_"), owner: owner, model: model, op: op, status: JobQueued, created: j.now(), input: input, cancel: cancel}
	j.all[x.id] = x
	v := x.view()
	go func() {
		defer cancel()
		out, err := f(ctx, func(ev imageapi.Event) {
			j.mu.Lock()
			defer j.mu.Unlock()
			if ev.Status == imageapi.StatusRunning {
				if x.started.IsZero() {
					x.started = j.now()
				}
				x.status = JobRunning
				x.progress = &ev.Progress
			}
		})
		finished(err)
		j.mu.Lock()
		defer j.mu.Unlock()
		x.finished = j.now()
		switch {
		case err == nil:
			x.status, x.out = JobDone, out
		case ctx.Err() == context.Canceled:
			x.status = JobCanceled
		default:
			x.status = JobFailed
			e, ok := apierr.As(err)
			if !ok {
				e = apierr.New(apierr.Internal, "internal error")
			}
			x.err = e
		}
		j.expireLocked()
		// Without further requests nothing else would free the memory.
		time.AfterFunc(jobTTL+time.Second, func() {
			j.mu.Lock()
			defer j.mu.Unlock()
			j.expireLocked()
		})
	}()
	return v, nil
}

// get returns a job of owner; others do not learn that it exists.
func (j *Jobs) get(id, owner string) (jobView, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.expireLocked()
	x := j.all[id]
	if x == nil || x.owner != owner {
		return jobView{}, apierr.New(apierr.NotFound, "job not found (results are kept for %d minutes)", int(jobTTL.Minutes()))
	}
	return x.view(), nil
}

// remove cancels a job and forgets its result.
func (j *Jobs) remove(id, owner string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	x := j.all[id]
	if x == nil || x.owner != owner {
		return apierr.New(apierr.NotFound, "job not found")
	}
	x.cancel()
	delete(j.all, id)
	return nil
}

// jobView is the API representation of a job.
type jobView struct {
	ID         string             `json:"id"`
	Model      string             `json:"model"`
	Operation  string             `json:"operation"`
	Status     string             `json:"status"`
	Progress   *imageapi.Progress `json:"progress,omitempty"`
	CreatedAt  time.Time          `json:"created_at"`
	StartedAt  *time.Time         `json:"started_at,omitempty"`
	FinishedAt *time.Time         `json:"finished_at,omitempty"`
	ExpiresAt  *time.Time         `json:"expires_at,omitempty"`
	Error      *jobError          `json:"error,omitempty"`
	Result     *imageResult       `json:"result,omitempty"`
	out        *ImageOutput
}

type jobError struct {
	Code    apierr.Code `json:"code"`
	Message string      `json:"message"`
}

func (x *imageJob) view() jobView {
	v := jobView{ID: x.id, Model: x.model, Operation: x.op, Status: x.status, CreatedAt: x.created.UTC(), out: x.out}
	if x.progress != nil && x.status == JobRunning {
		p := *x.progress
		v.Progress = &p
	}
	stamp := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		t = t.UTC()
		return &t
	}
	v.StartedAt, v.FinishedAt = stamp(x.started), stamp(x.finished)
	if !x.finished.IsZero() {
		v.ExpiresAt = stamp(x.finished.Add(jobTTL))
	}
	if x.err != nil {
		v.Error = &jobError{Code: x.err.Code, Message: x.err.Message}
	}
	return v
}

// ---------------------------------------------------------------- request context

type slotKey struct{}

type slot struct {
	release func()
	taken   bool // by a background job
}

// WithSlot records the concurrency slot of a request in ctx. finish releases
// it at the end of the request unless a background job has taken it over.
func WithSlot(ctx context.Context, release func()) (_ context.Context, finish func()) {
	s := &slot{release: release}
	return context.WithValue(ctx, slotKey{}, s), func() {
		if !s.taken {
			s.release()
		}
	}
}

type backgroundKey struct{}

func isBackground(ctx context.Context) bool { return ctx.Value(backgroundKey{}) != nil }

// wantsAsync reports whether the client asked for a background job (RFC 7240).
func wantsAsync(r *http.Request) bool {
	for _, h := range r.Header.Values("Prefer") {
		for p := range strings.SplitSeq(h, ",") {
			p, _, _ = strings.Cut(p, ";")
			if strings.EqualFold(strings.TrimSpace(p), "respond-async") {
				return true
			}
		}
	}
	return false
}

// startImageJob runs a prepared request in the background and answers 202.
func (g *Gateway) startImageJob(w http.ResponseWriter, r *http.Request, p *authz.Principal, m core.Model, run *imageRun, start time.Time) {
	ctx := context.WithValue(context.WithoutCancel(r.Context()), backgroundKey{}, true)
	s, _ := ctx.Value(slotKey{}).(*slot)
	v, err := g.Jobs.start(ctx, limitKey(p), m.D.Slug, run.req.Op, run.inputSize(), run.do, func(err error) {
		if s != nil {
			s.release()
		}
		g.record(p, m, start, 0, 0, err)
	})
	if err != nil {
		g.record(p, m, start, 0, 0, err)
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	if s != nil {
		s.taken = true // the job releases it
	}
	w.Header().Set("Location", "/api/v1/jobs/"+v.ID)
	w.Header().Set("Preference-Applied", "respond-async")
	httpx.WriteJSON(w, http.StatusAccepted, v)
}

// GetJob serves GET /api/v1/jobs/{id}.
func (g *Gateway) GetJob(w http.ResponseWriter, r *http.Request, p *authz.Principal) {
	if !p.AllowSurface(authz.SurfaceInference) {
		httpx.WriteError(w, r, g.Log, apierr.New(apierr.Forbidden, "this API key lacks the inference scope"))
		return
	}
	v, err := g.Jobs.get(r.PathValue("id"), limitKey(p))
	if err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	if v.out != nil {
		res := newImageResult(v.out)
		v.Result = &res
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

// DeleteJob serves DELETE /api/v1/jobs/{id}: it cancels a running job.
func (g *Gateway) DeleteJob(w http.ResponseWriter, r *http.Request, p *authz.Principal) {
	if !p.AllowSurface(authz.SurfaceInference) {
		httpx.WriteError(w, r, g.Log, apierr.New(apierr.Forbidden, "this API key lacks the inference scope"))
		return
	}
	if err := g.Jobs.remove(r.PathValue("id"), limitKey(p)); err != nil {
		httpx.WriteError(w, r, g.Log, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
