package gateway

import (
	"context"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
)

type callerKey struct{}

// WithCaller records the principal of an inference request in ctx; the
// queue uses it for fairness between callers.
func WithCaller(ctx context.Context, p *authz.Principal) context.Context {
	return context.WithValue(ctx, callerKey{}, limitKey(p))
}

func callerFrom(ctx context.Context) string {
	if s, ok := ctx.Value(callerKey{}).(string); ok {
		return s
	}
	return "anonymous"
}

// Queue admits inference requests to model backends (ARCHITECTURE.md §7,
// "Request queueing").
//
// Every deployment has a number of slots: the node's effective num_parallel
// (what the backend processes at once) plus one, so the backend already has
// the next request when one finishes and never idles for a network round
// trip. Requests beyond that wait on the dashboard instead of piling up in
// the backend's FIFO queue. When a slot frees, the waiting request whose
// caller (API key, or user for web sessions) currently runs the fewest
// requests on that model goes next; among those the caller served least
// recently, then arrival order (round robin between callers). A batch job
// that queues many requests therefore cannot starve an interactive user:
// they alternate. Queue length and waiting time are bounded by settings
// (max_queue_per_model, queue_timeout_seconds); both answer 429 with
// Retry-After.
type Queue struct {
	mu     sync.Mutex
	seq    uint64
	models map[string]*modelQueue
}

type modelQueue struct {
	running int
	byKey   map[string]int
	grants  uint64
	served  map[string]uint64 // key → grant number of its last grant
	waiting []*waiter
}

type waiter struct {
	key     string
	seq     uint64
	ready   chan struct{}
	granted bool
}

// NewQueue returns an empty queue.
func NewQueue() *Queue { return &Queue{models: map[string]*modelQueue{}} }

// QueueStats is the load of one deployment.
type QueueStats struct {
	InFlight int `json:"in_flight"`
	Queued   int `json:"queued"`
}

// Stats returns the current load of a deployment.
func (q *Queue) Stats(deploymentID string) QueueStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	mq := q.models[deploymentID]
	if mq == nil {
		return QueueStats{}
	}
	return QueueStats{InFlight: mq.running, Queued: len(mq.waiting)}
}

// Acquire waits for a slot of deployment id (slots ≥ 1). maxQueue (0 =
// unlimited) bounds the waiting requests, timeout (0 = none) the wait; ctx
// ends the wait too. release must be called exactly once when the backend
// is done with the request.
func (q *Queue) Acquire(ctx context.Context, id, key string, slots, maxQueue int, timeout time.Duration) (release func(), err error) {
	slots = max(slots, 1)
	q.mu.Lock()
	mq := q.models[id]
	if mq == nil {
		mq = &modelQueue{byKey: map[string]int{}, served: map[string]uint64{}}
		q.models[id] = mq
	}
	if mq.running < slots && len(mq.waiting) == 0 {
		q.grantLocked(mq, key)
		q.mu.Unlock()
		return q.releaser(id, key, slots), nil
	}
	if maxQueue > 0 && len(mq.waiting) >= maxQueue {
		q.mu.Unlock()
		e := apierr.New(apierr.RateLimited, "model is busy: %d requests are already waiting", maxQueue)
		e.RetryAfter = 5
		return nil, e
	}
	q.seq++
	w := &waiter{key: key, seq: q.seq, ready: make(chan struct{})}
	mq.waiting = append(mq.waiting, w)
	q.dispatchLocked(mq, slots) // slots may have grown since the last release
	q.mu.Unlock()

	var timer <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timer = t.C
	}
	select {
	case <-w.ready:
		return q.releaser(id, key, slots), nil
	case <-ctx.Done():
		err = ctxErr(ctx)
	case <-timer:
		e := apierr.New(apierr.RateLimited, "model is busy: no free slot within %s", timeout.Round(time.Second))
		e.RetryAfter = 10
		err = e
	}
	q.mu.Lock()
	if w.granted {
		// Granted while we gave up: hand the slot on.
		q.mu.Unlock()
		q.releaser(id, key, slots)()
		return nil, err
	}
	for i, x := range mq.waiting {
		if x == w {
			mq.waiting = append(mq.waiting[:i], mq.waiting[i+1:]...)
			break
		}
	}
	q.cleanupLocked(id, mq)
	q.mu.Unlock()
	return nil, err
}

func (q *Queue) grantLocked(mq *modelQueue, key string) {
	mq.running++
	mq.byKey[key]++
	mq.grants++
	mq.served[key] = mq.grants
}

// dispatchLocked grants free slots to waiters: fewest running requests per
// key first, then the key served least recently, then by arrival.
func (q *Queue) dispatchLocked(mq *modelQueue, slots int) {
	before := func(a, b *waiter) bool {
		if na, nb := mq.byKey[a.key], mq.byKey[b.key]; na != nb {
			return na < nb
		}
		if sa, sb := mq.served[a.key], mq.served[b.key]; sa != sb {
			return sa < sb
		}
		return a.seq < b.seq
	}
	for mq.running < slots && len(mq.waiting) > 0 {
		best := 0
		for i, w := range mq.waiting[1:] {
			if before(w, mq.waiting[best]) {
				best = i + 1
			}
		}
		w := mq.waiting[best]
		mq.waiting = append(mq.waiting[:best], mq.waiting[best+1:]...)
		w.granted = true
		q.grantLocked(mq, w.key)
		close(w.ready)
	}
}

func (q *Queue) releaser(id, key string, slots int) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			mq := q.models[id]
			mq.running--
			if mq.byKey[key]--; mq.byKey[key] <= 0 {
				delete(mq.byKey, key)
			}
			q.dispatchLocked(mq, slots)
			q.cleanupLocked(id, mq)
		})
	}
}

func (q *Queue) cleanupLocked(id string, mq *modelQueue) {
	if mq.running == 0 && len(mq.waiting) == 0 {
		delete(q.models, id)
	}
}

// Slots is the number of concurrent requests the dashboard sends to a
// deployment: the node's effective num_parallel (admin limit, else the
// node's reported OLLAMA_NUM_PARALLEL, else 1) plus one request in reserve.
// whisper-server transcribes one file at a time, so whisper deployments get
// 1 + 1.
func Slots(m core.Model) int {
	parallel := 1
	if m.D != nil && m.D.Driver != "whispercpp" && m.N != nil {
		switch {
		case m.N.Limits.NumParallel > 0:
			parallel = int(m.N.Limits.NumParallel)
		case m.N.Ceilings.NumParallel > 0:
			parallel = int(m.N.Ceilings.NumParallel)
		}
	}
	return parallel + 1
}
