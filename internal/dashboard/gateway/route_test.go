package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

const gib = int64(1) << 30

// sim is a queue with controllable nodes, heartbeats and clock.
type sim struct {
	t       *testing.T
	q       *Queue
	clock   time.Time
	loaded  map[string][]store.LoadedModel
	beat    map[string]time.Time
	offline map[string]bool
}

func newSim(t *testing.T) *sim {
	s := &sim{t: t, q: NewQueue(), clock: time.Unix(1_800_000_000, 0), loaded: map[string][]store.LoadedModel{},
		beat: map[string]time.Time{}, offline: map[string]bool{}}
	s.q.now = func() time.Time { return s.clock }
	s.q.Loaded = func(n *store.Node) ([]store.LoadedModel, time.Time) { return s.loaded[n.ID], s.beat[n.ID] }
	s.q.Online = func(id string) bool { return !s.offline[id] }
	return s
}

// heartbeat reports the models (name → GiB) resident on a node.
func (s *sim) heartbeat(node string, models map[string]int64) {
	s.clock = s.clock.Add(15 * time.Second)
	s.beat[node] = s.clock
	s.loaded[node] = nil
	for m, size := range models {
		s.loaded[node] = append(s.loaded[node], store.LoadedModel{Driver: "ollama", Model: m, SizeBytes: size * gib})
	}
}

func dep(model string, ramGiB int64) *store.Deployment {
	return &store.Deployment{ID: model, Slug: model, Driver: "ollama", Template: catalog.Template{
		ModelRef: catalog.ModelRef{Name: model}, Requirements: catalog.Requirements{RAM: catalog.Size(ramGiB * gib)}}}
}

func node(id string, ramGiB int64, parallel int32) *store.Node {
	return &store.Node{ID: id, Limits: store.Limits{MaxRAMBytes: ramGiB * gib, NumParallel: parallel}}
}

// targets places d on nodes with the given RAM overcommit ratio; priorities
// are prio, or 1, 2, … when nil.
func targets(d *store.Deployment, overcommit float64, prio []int, nodes ...*store.Node) []Target {
	var out []Target
	for i, n := range nodes {
		p := i + 1
		if prio != nil {
			p = prio[i]
		}
		out = append(out, newTarget(d, core.ModelNode{N: n, Priority: p, Ready: true}, overcommit))
	}
	return out
}

// start sends a request and expects it on node want.
func (s *sim) start(d *store.Deployment, ts []Target, want string) *Ticket {
	s.t.Helper()
	tk, err := s.q.Acquire(context.Background(), d.ID, "k", ts, 0, time.Millisecond)
	if err != nil {
		s.t.Fatalf("%s: %v", d.ID, err)
	}
	if got := tk.target.Node.ID; got != want {
		s.t.Fatalf("%s went to %s, want %s", d.ID, got, want)
	}
	return tk
}

// run is a whole successful request.
func (s *sim) run(d *store.Deployment, ts []Target, want string) {
	s.t.Helper()
	tk := s.start(d, ts, want)
	tk.Loaded()
	tk.Release()
}

func TestRoutePriorityAndOverflow(t *testing.T) {
	s := newSim(t)
	d := dep("m", 4)
	ts := targets(d, 1, nil, node("a", 16, 2), node("b", 16, 1))
	s.run(d, ts, "a")
	s.run(d, ts, "a") // sequential requests stay on the preferred node
	a1 := s.start(d, ts, "a")
	s.start(d, ts, "a")
	b1 := s.start(d, ts, "b") // a processes its two: b takes the overflow
	s.start(d, ts, "a")       // all busy: next in line on a, then b
	s.start(d, ts, "b")
	if _, err := s.q.Acquire(context.Background(), d.ID, "k", ts, 0, time.Millisecond); err == nil {
		t.Fatal("more requests than slots")
	}
	// A waiting request takes the first slot that frees, wherever it is.
	got := make(chan string, 1)
	go func() {
		tk, err := s.q.Acquire(context.Background(), d.ID, "k", ts, 0, 0)
		if err != nil {
			got <- err.Error()
			return
		}
		got <- tk.target.Node.ID
	}()
	for s.q.Stats(d.ID).Queued == 0 {
		time.Sleep(time.Millisecond)
	}
	b1.Release()
	if g := <-got; g != "b" {
		t.Fatalf("waiter went to %s", g)
	}
	a1.Release()
	if st := s.q.Stats(d.ID); st.InFlight != 4 || st.Nodes["a"] != 2 || st.Nodes["b"] != 2 {
		t.Fatalf("stats %+v", st)
	}
}

func TestRouteEqualPriorityShares(t *testing.T) {
	s := newSim(t)
	d := dep("m", 4)
	ts := targets(d, 1, []int{1, 1, 2}, node("a", 16, 2), node("b", 16, 2), node("c", 16, 2))
	s.heartbeat("b", map[string]int64{"m": 4})
	s.start(d, ts, "b") // already loaded there
	s.start(d, ts, "a") // less loaded
	s.start(d, ts, "b") // tie: loaded known by heartbeat
	s.start(d, ts, "a")
	s.start(d, ts, "c")
}

func TestRouteOffline(t *testing.T) {
	s := newSim(t)
	d := dep("m", 4)
	ts := targets(d, 1, nil, node("a", 16, 1), node("b", 16, 1))
	s.offline["a"] = true
	s.start(d, ts, "b")
	s.start(d, ts, "b")
	s.start(d, ts, "a") // last resort
}

func TestRouteMemoryFallback(t *testing.T) {
	x, m := dep("x:latest", 10), dep("m", 8)
	a, b := node("a", 16, 2), node("b", 16, 2)

	t.Run("other model loaded", func(t *testing.T) {
		s := newSim(t)
		ts := targets(m, 2, nil, a, b)
		s.heartbeat("a", map[string]int64{"x": 10})
		s.run(m, ts, "b")
		// Without overcommit the memory is not looked at.
		s.run(m, targets(m, 1, nil, a, b), "a")
		// Room next to the other model.
		s.heartbeat("a", map[string]int64{"x": 8})
		s.run(m, ts, "a")
	})
	t.Run("unloaded again", func(t *testing.T) {
		s := newSim(t)
		ts := targets(m, 2, nil, a, b)
		s.heartbeat("a", map[string]int64{"x": 10})
		past := s.clock.Add(time.Minute)
		s.loaded["a"][0].ExpiresAt = &past
		s.run(m, ts, "b")
		s.clock = s.clock.Add(2 * time.Minute) // keep_alive ran out
		s.run(m, ts, "a")
	})
	t.Run("between heartbeats", func(t *testing.T) {
		s := newSim(t)
		ts := targets(m, 2, nil, a, b)
		s.heartbeat("a", nil)
		tk := s.start(x, targets(x, 2, nil, a), "a")
		s.start(m, ts, "b") // x is being loaded
		tk.Loaded()
		tk.Release()
		s.start(m, ts, "b") // x stays loaded
		s.heartbeat("a", nil)
		s.start(m, ts, "a") // the heartbeat says x is gone
	})
	t.Run("model itself loaded", func(t *testing.T) {
		s := newSim(t)
		s.heartbeat("a", map[string]int64{"x": 10, "m:latest": 8})
		s.run(m, targets(m, 2, nil, a, b), "a")
	})
	t.Run("busy with this model", func(t *testing.T) {
		s := newSim(t)
		ts := targets(m, 2, nil, a, b)
		s.start(m, ts, "a")
		s.start(m, ts, "a") // still loading, but that is where it will be
		s.start(m, ts, "b")
	})
	t.Run("no room anywhere", func(t *testing.T) {
		s := newSim(t)
		ts := targets(m, 2, nil, a, b)
		s.heartbeat("a", map[string]int64{"x": 10})
		s.heartbeat("b", map[string]int64{"x": 10})
		s.run(m, ts, "a") // idle models are unloaded: preferred node
		// x may have been unloaded for m: do not count on it being there.
		s.start(m, ts, "a").Loaded()
		s.run(x, targets(x, 2, nil, a, b), "b")
	})
	t.Run("busy models block", func(t *testing.T) {
		s := newSim(t)
		ts := targets(m, 2, nil, a, b)
		s.start(x, targets(x, 2, nil, a), "a").Loaded()
		s.heartbeat("a", map[string]int64{"x": 10})
		s.heartbeat("b", map[string]int64{"x": 10})
		first := s.start(m, ts, "b") // b can unload x at once
		first.Loaded()
		s.start(m, ts, "b").Loaded()
		s.start(m, ts, "b") // waiting behind itself beats waiting for x
		s.start(m, ts, "a") // only slot left
		first.Release()
		s.start(m, ts, "b") // a is still waiting for x
	})
	t.Run("single node", func(t *testing.T) {
		s := newSim(t)
		s.start(x, targets(x, 2, nil, a), "a").Loaded()
		s.start(m, targets(m, 2, nil, a), "a")
	})
}

func TestRouteMaxLoadedModels(t *testing.T) {
	s := newSim(t)
	m := dep("m", 1)
	a, b := node("a", 64, 1), node("b", 64, 1)
	a.Ceilings.MaxLoadedModels = 2
	s.heartbeat("a", map[string]int64{"x": 1, "y": 1})
	s.run(m, targets(m, 1.5, nil, a, b), "b")
	s.heartbeat("a", map[string]int64{"x": 1})
	s.run(m, targets(m, 1.5, nil, a, b), "a")
}

func TestRouteGPUMemory(t *testing.T) {
	s := newSim(t)
	m := dep("m", 8)
	a, b := node("a", 64, 1), node("b", 64, 1)
	a.Hardware.GPUs = []store.GPU{{VRAMBytes: 12 * gib}}
	s.beat["a"] = s.clock
	s.loaded["a"] = []store.LoadedModel{{Driver: "ollama", Model: "x", SizeBytes: 10 * gib, VRAMBytes: 10 * gib}}
	s.run(m, targets(m, 2, nil, a, b), "b") // plenty of RAM, but the GPU is taken
	m.Defaults = map[string]any{"num_gpu": float64(0)}
	s.run(m, targets(m, 2, nil, a, b), "a")
}

func TestNodeUnavailable(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{apierr.New(apierr.Unavailable, "node unreachable"), true},
		{apierr.New(apierr.UpstreamError, "backend error (500): model requires more system memory (9 GiB) than is available (4 GiB)"), true},
		{apierr.New(apierr.UpstreamError, "backend error (500): boom"), false},
		{apierr.New(apierr.Validation, "bad"), false},
		{errors.New("x"), false},
	} {
		if got := nodeUnavailable(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}
