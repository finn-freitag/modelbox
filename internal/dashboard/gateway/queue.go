package gateway

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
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

// Queue admits inference requests to model backends and chooses the node
// (ARCHITECTURE.md §7, "Request queueing" and "Node selection").
//
// Every node of a deployment has a number of slots: its effective
// num_parallel (what the backend processes at once) plus one, so the backend
// already has the next request when one finishes and never idles for a
// network round trip. Requests beyond that wait on the dashboard instead of
// piling up in the backend's FIFO queue. When a slot frees, the waiting
// request whose caller (API key, or user for web sessions) currently runs the
// fewest requests on that model goes next; among those the caller served
// least recently, then arrival order (round robin between callers). A batch
// job that queues many requests therefore cannot starve an interactive user:
// they alternate. Queue length and waiting time are bounded by settings
// (max_queue_per_model, queue_timeout_seconds); both answer 429 with
// Retry-After.
//
// A request goes to the node with the best tier (see the tier constants),
// then the best priority, then the lowest load. So the preferred node is used
// while it has capacity, the next ones take the overflow, and a node with RAM
// overcommit whose memory is taken by other models is passed over.
type Queue struct {
	// Loaded returns the models resident on a node and the time of that
	// information (nil = unknown).
	Loaded func(n *store.Node) ([]store.LoadedModel, time.Time)
	// Online reports whether a node is connected (nil = always).
	Online func(nodeID string) bool

	now func() time.Time

	mu     sync.Mutex
	seq    uint64
	models map[string]*modelQueue
	nodes  map[string]map[string]*activity // node id → model key
	// evicted is when a model that needed the memory of others was last sent
	// to a node: which of them are still loaded is only known after the next
	// heartbeat.
	evicted map[string]time.Time
}

type modelQueue struct {
	nodes   map[string]*nodeSlots
	byKey   map[string]int
	grants  uint64
	served  map[string]uint64 // key → grant number of its last grant
	waiting []*waiter
}

// nodeSlots are the requests of one deployment on one node.
type nodeSlots struct {
	running int
	last    uint64 // grant number of the last grant
}

type waiter struct {
	key     string
	seq     uint64
	targets []Target
	ready   chan struct{}
	ticket  *Ticket // set when granted
}

// Target is a node a request may go to.
type Target struct {
	Node     *store.Node
	Priority int // 1 = preferred
	Parallel int // requests the backend processes at once (≥ 1)
	// Overcommit: the node's models may need more RAM than it has, so its
	// memory has to be checked.
	Overcommit bool
	use        modelUse
}

// slots is the number of requests sent to the node at the same time.
func (t *Target) slots() int { return max(t.Parallel, 1) + 1 }

// newTarget describes node n as a target for deployment d.
func newTarget(d *store.Deployment, n core.ModelNode, overcommit float64) Target {
	return Target{Node: n.N, Priority: n.Priority, Parallel: parallel(d, n.N), Overcommit: overcommit > 1, use: newModelUse(d, n.N)}
}

// parallel is how many requests the backend processes at once: the node's
// effective num_parallel (admin limit, else the node's reported
// OLLAMA_NUM_PARALLEL, else 1). whisper-server and sd-server work on one request at a
// time.
func parallel(d *store.Deployment, n *store.Node) int {
	switch {
	case oneModel(d.Driver):
		return 1
	case n.Limits.NumParallel > 0:
		return int(n.Limits.NumParallel)
	case n.Ceilings.NumParallel > 0:
		return int(n.Ceilings.NumParallel)
	}
	return 1
}

// Ticket is the permission to send one request to the chosen target.
type Ticket struct {
	Index int // of the chosen target

	q      *Queue
	id     string
	key    string
	target Target
	act    *activity // nil without overcommit
	evicts bool      // other models have to be unloaded first
	loaded bool
	once   sync.Once
}

// NewQueue returns an empty queue.
func NewQueue() *Queue {
	return &Queue{now: time.Now, models: map[string]*modelQueue{}, nodes: map[string]map[string]*activity{}, evicted: map[string]time.Time{}}
}

// QueueStats is the load of one deployment.
type QueueStats struct {
	InFlight int
	Queued   int
	Nodes    map[string]int // node id → requests in flight
}

// Stats returns the current load of a deployment.
func (q *Queue) Stats(deploymentID string) QueueStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	mq := q.models[deploymentID]
	if mq == nil {
		return QueueStats{}
	}
	s := QueueStats{Queued: len(mq.waiting), Nodes: map[string]int{}}
	for id, n := range mq.nodes {
		s.InFlight += n.running
		s.Nodes[id] = n.running
	}
	return s
}

// Acquire waits for a slot of deployment id on one of the targets (at least
// one). maxQueue (0 = unlimited) bounds the waiting requests, timeout (0 =
// none) the wait; ctx ends the wait too. Release must be called on the ticket
// when the backend is done with the request.
func (q *Queue) Acquire(ctx context.Context, id, key string, targets []Target, maxQueue int, timeout time.Duration) (*Ticket, error) {
	q.mu.Lock()
	mq := q.models[id]
	if mq == nil {
		mq = &modelQueue{nodes: map[string]*nodeSlots{}, byKey: map[string]int{}, served: map[string]uint64{}}
		q.models[id] = mq
	}
	q.seq++
	w := &waiter{key: key, seq: q.seq, targets: targets, ready: make(chan struct{})}
	mq.waiting = append(mq.waiting, w)
	q.dispatchLocked(id, mq)
	if w.ticket != nil {
		q.mu.Unlock()
		return w.ticket, nil
	}
	if maxQueue > 0 && len(mq.waiting) > maxQueue {
		q.dropLocked(id, mq, w)
		q.mu.Unlock()
		e := apierr.New(apierr.RateLimited, "model is busy: %d requests are already waiting", maxQueue)
		e.RetryAfter = 5
		return nil, e
	}
	q.mu.Unlock()

	var timer <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timer = t.C
	}
	var err error
	select {
	case <-w.ready:
		return w.ticket, nil
	case <-ctx.Done():
		err = ctxErr(ctx)
	case <-timer:
		e := apierr.New(apierr.RateLimited, "model is busy: no free slot within %s", timeout.Round(time.Second))
		e.RetryAfter = 10
		err = e
	}
	q.mu.Lock()
	t := w.ticket
	if t == nil {
		q.dropLocked(id, mq, w)
	}
	q.mu.Unlock()
	if t != nil {
		// Granted while we gave up: hand the slot on.
		t.Release()
	}
	return nil, err
}

// dropLocked removes a waiter that gives up.
func (q *Queue) dropLocked(id string, mq *modelQueue, w *waiter) {
	for i, x := range mq.waiting {
		if x == w {
			mq.waiting = append(mq.waiting[:i], mq.waiting[i+1:]...)
			break
		}
	}
	q.cleanupLocked(id, mq)
}

// dispatchLocked grants free slots to waiters: fewest running requests per
// key first, then the key served least recently, then by arrival. A waiter
// whose targets are all full does not hold up the others.
func (q *Queue) dispatchLocked(id string, mq *modelQueue) {
	before := func(a, b *waiter) bool {
		if na, nb := mq.byKey[a.key], mq.byKey[b.key]; na != nb {
			return na < nb
		}
		if sa, sb := mq.served[a.key], mq.served[b.key]; sa != sb {
			return sa < sb
		}
		return a.seq < b.seq
	}
	for {
		best := -1
		for i, w := range mq.waiting {
			if mq.free(w.targets) && (best < 0 || before(w, mq.waiting[best])) {
				best = i
			}
		}
		if best < 0 {
			return
		}
		w := mq.waiting[best]
		mq.waiting = append(mq.waiting[:best], mq.waiting[best+1:]...)
		q.grantLocked(id, mq, w)
		close(w.ready)
	}
}

func (mq *modelQueue) running(nodeID string) int {
	if n := mq.nodes[nodeID]; n != nil {
		return n.running
	}
	return 0
}

// free reports whether some target has a free slot.
func (mq *modelQueue) free(targets []Target) bool {
	for i := range targets {
		if mq.running(targets[i].Node.ID) < targets[i].slots() {
			return true
		}
	}
	return false
}

// Tiers of a node with a free slot, best first.
const (
	// The backend can start at once.
	tierNow = iota
	// It can start after unloading idle models.
	tierUnload
	// It is busy with this model: the request waits as the next one.
	tierNext
	// The memory is held by models that are processing other requests: the
	// request waits in the backend until they are done.
	tierBlocked
	// The node lost its connection.
	tierOffline
)

// pickLocked chooses the target for a request; some target must be free.
func (q *Queue) pickLocked(mq *modelQueue, targets []Target) (best int, state room) {
	type score struct {
		tier, priority int
		load           float64
		cold           int
		last           uint64
	}
	var top score
	best = -1
	for i := range targets {
		t := &targets[i]
		run := mq.running(t.Node.ID)
		if run >= t.slots() {
			continue
		}
		r := q.roomLocked(t)
		s := score{priority: t.Priority, load: float64(run) / float64(max(t.Parallel, 1))}
		switch {
		case q.Online != nil && !q.Online(t.Node.ID):
			s.tier = tierOffline
		case r == roomBlocked:
			s.tier = tierBlocked
		case run >= max(t.Parallel, 1):
			s.tier = tierNext
		case r == roomIdle:
			s.tier = tierUnload
		}
		if n := mq.nodes[t.Node.ID]; n != nil {
			s.last = n.last
		}
		if !q.residentLocked(t) {
			s.cold = 1
		}
		if best < 0 || cmp.Or(cmp.Compare(s.tier, top.tier), cmp.Compare(s.priority, top.priority), cmp.Compare(s.load, top.load),
			cmp.Compare(s.cold, top.cold), cmp.Compare(s.last, top.last)) < 0 {
			best, top, state = i, s, r
		}
	}
	return best, state
}

// residentLocked reports whether the model is loaded on the target's node, as
// far as known. Equal nodes only get a model loaded when they are needed.
func (q *Queue) residentLocked(t *Target) bool {
	if a := q.nodes[t.Node.ID][t.use.key]; a != nil && !a.usedAt.IsZero() {
		return true
	}
	loaded, _ := q.loaded(t.Node)
	for _, m := range loaded {
		if loadedKey(m.Driver, m.Model) == t.use.key {
			return true
		}
	}
	return false
}

func (q *Queue) grantLocked(id string, mq *modelQueue, w *waiter) {
	i, state := q.pickLocked(mq, w.targets)
	t := w.targets[i]
	mq.grants++
	mq.byKey[w.key]++
	mq.served[w.key] = mq.grants
	n := mq.nodes[t.Node.ID]
	if n == nil {
		n = &nodeSlots{}
		mq.nodes[t.Node.ID] = n
	}
	n.running++
	n.last = mq.grants
	w.ticket = &Ticket{Index: i, q: q, id: id, key: w.key, target: t}
	if t.Overcommit {
		a := q.activityLocked(&t)
		if a.inFlight == 0 {
			a.waiting = state == roomBlocked
		}
		a.inFlight++
		w.ticket.act = a
		if state != roomFree {
			w.ticket.evicts = true
			q.evicted[t.Node.ID] = q.now()
		}
	}
}

// Loaded records that the backend started to answer: the model is in memory.
func (t *Ticket) Loaded() {
	t.q.mu.Lock()
	defer t.q.mu.Unlock()
	t.loaded = true
	if t.act == nil {
		return
	}
	now := t.q.now()
	if t.evicts {
		t.q.evicted[t.target.Node.ID] = now
	}
	t.act.usedAt, t.act.waiting = now, false
}

// Release frees the slot; further calls do nothing.
func (t *Ticket) Release() {
	t.once.Do(func() {
		q := t.q
		q.mu.Lock()
		defer q.mu.Unlock()
		if a := t.act; a != nil {
			a.inFlight--
			if t.loaded {
				a.usedAt = q.now()
			}
			if a.inFlight == 0 && a.usedAt.IsZero() {
				if acts := q.nodes[t.target.Node.ID]; acts[t.target.use.key] == a {
					delete(acts, t.target.use.key)
				}
			}
		}
		mq := q.models[t.id]
		mq.nodes[t.target.Node.ID].running--
		if mq.byKey[t.key]--; mq.byKey[t.key] <= 0 {
			delete(mq.byKey, t.key)
		}
		q.dispatchLocked(t.id, mq)
		q.cleanupLocked(t.id, mq)
	})
}

func (q *Queue) cleanupLocked(id string, mq *modelQueue) {
	if len(mq.waiting) > 0 {
		return
	}
	for _, n := range mq.nodes {
		if n.running > 0 {
			return
		}
	}
	delete(q.models, id)
}
