package gateway

import (
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// room says what starting a model on a node would take.
type room int

const (
	roomFree    room = iota // loaded already, or fits next to the loaded models
	roomIdle                // other models have to be unloaded, all of them idle
	roomBlocked             // memory is held by models that are processing requests
)

// heartbeatSlack is how much older than the last heartbeat's arrival a
// request may be and still not be covered by it (the node collects the list a
// moment before it arrives).
const heartbeatSlack = 2 * time.Second

// modelUse describes a model for the memory accounting.
type modelUse struct {
	key    string // driver + normalized model name
	driver string
	bytes  int64 // RAM requirement of the template
	gpu    bool  // expected to be loaded into VRAM
}

// oneModel reports whether a driver's backend holds a single model, which it
// replaces when another one is needed, and processes one request at a time.
func oneModel(driver string) bool {
	return driver == catalog.DriverWhisperCPP || driver == catalog.DriverSDCPP || driver == catalog.DriverRembg
}

func loadedKey(driver, model string) string {
	if driver == "ollama" {
		model = catalog.NormalizeOllamaName(model)
	}
	return driver + "\x00" + model
}

func newModelUse(d *store.Deployment, n *store.Node) modelUse {
	u := modelUse{key: loadedKey(d.Driver, d.Template.ModelRef.Key()), driver: d.Driver, bytes: d.Template.Requirements.RAM.Bytes()}
	u.gpu = d.Driver == "ollama" && len(n.Hardware.GPUs) > 0 && core.NodeCapacity(n).VRAM > 0 && !cpuOnly(d)
	return u
}

// cpuOnly reports whether the deployment keeps the model off the GPU.
func cpuOnly(d *store.Deployment) bool {
	v, ok := d.Defaults["num_gpu"]
	if !ok {
		v = d.Template.Defaults["num_gpu"]
	}
	switch x := v.(type) {
	case float64:
		return x == 0
	case int64:
		return x == 0
	case int:
		return x == 0
	}
	return false
}

// activity is what the dashboard knows about a model on a node from its own
// requests. It bridges the time between heartbeats (15 s).
type activity struct {
	use      modelUse
	inFlight int
	// usedAt is when the model last answered: it was loaded then.
	usedAt time.Time
	// waiting: requests were sent although the memory was held by busy
	// models, and none was answered yet – the model is not loaded.
	waiting bool
}

// roomLocked evaluates the memory of a target's node for its model. Nodes
// without RAM overcommit always have room: their reservations fit.
func (q *Queue) roomLocked(t *Target) room {
	if !t.Overcommit {
		return roomFree
	}
	type usage struct {
		driver    string
		ram, vram int64
		busy      bool
		// unsure: possibly unloaded for another model since the heartbeat.
		unsure bool
	}
	now := q.now()
	evicted := q.evicted[t.Node.ID]
	resident := map[string]usage{}
	loaded, at := q.loaded(t.Node)
	for _, m := range loaded {
		if m.ExpiresAt != nil && m.ExpiresAt.Before(now) {
			continue
		}
		vram := min(m.VRAMBytes, m.SizeBytes)
		resident[loadedKey(m.Driver, m.Model)] = usage{driver: m.Driver, ram: m.SizeBytes - vram, vram: vram,
			unsure: evicted.After(at.Add(-heartbeatSlack))}
	}
	acts := q.nodes[t.Node.ID]
	for key, a := range acts {
		r, known := resident[key]
		switch {
		case a.inFlight > 0 && a.waiting && !known && key == t.use.key:
			continue // still waiting for memory itself
		case a.inFlight > 0:
			r.busy = true
		case a.usedAt.IsZero() || a.usedAt.Before(at.Add(-heartbeatSlack)):
			delete(acts, key) // the heartbeat knows better
			continue
		}
		r.unsure = !r.busy && evicted.After(a.usedAt)
		if !known {
			r.driver = a.use.driver
			if a.use.gpu {
				r.vram = a.use.bytes
			} else {
				r.ram = a.use.bytes
			}
		}
		resident[key] = r
	}
	if r, ok := resident[t.use.key]; ok && !r.unsure {
		return roomFree
	}
	delete(resident, t.use.key)

	budget := core.NodeCapacity(t.Node)
	maxLoaded := int(t.Node.Limits.MaxLoadedModels)
	if maxLoaded <= 0 {
		maxLoaded = int(t.Node.Ceilings.MaxLoadedModels)
	}
	fits := func(busyOnly bool) bool {
		var ram, vram int64
		count := 0
		for _, r := range resident {
			if busyOnly && !r.busy {
				continue
			}
			if r.driver == t.use.driver && oneModel(r.driver) {
				continue // it is replaced
			}
			ram += r.ram
			vram += r.vram
			if r.driver == "ollama" {
				count++
			}
		}
		if t.use.driver == "ollama" && maxLoaded > 0 && count >= maxLoaded {
			return false
		}
		if t.use.gpu {
			if t.use.bytes <= budget.VRAM-vram {
				return true
			}
			if vram > 0 {
				return false // Ollama unloads models rather than splitting
			}
			return t.use.bytes <= budget.RAM+budget.VRAM-ram
		}
		return budget.RAM <= 0 || t.use.bytes <= budget.RAM-ram
	}
	switch {
	case fits(false):
		return roomFree
	case fits(true):
		return roomIdle
	}
	return roomBlocked
}

func (q *Queue) loaded(n *store.Node) ([]store.LoadedModel, time.Time) {
	if q.Loaded != nil {
		return q.Loaded(n)
	}
	return nil, time.Time{}
}

// activityLocked returns the activity entry of a target (created if needed).
func (q *Queue) activityLocked(t *Target) *activity {
	acts := q.nodes[t.Node.ID]
	if acts == nil {
		acts = map[string]*activity{}
		q.nodes[t.Node.ID] = acts
	}
	a := acts[t.use.key]
	if a == nil {
		a = &activity{use: t.use}
		acts[t.use.key] = a
	}
	return a
}
