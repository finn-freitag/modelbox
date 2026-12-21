// Package scheduler places deployments on nodes. It is pure (no I/O): callers
// pass a snapshot of nodes and their reservations and get a decision plus a
// human-readable explanation for every node.
//
// Rules (ARCHITECTURE.md §4): a node fits when it is online, not revoked, runs
// the deployment's driver in a healthy state and has enough free budget
// (effective capacity − reservations of deployments already placed) for RAM,
// disk and – when the template needs it – VRAM. Effective capacity is the
// admin limit, else the node.yaml ceiling, else detected hardware. Among
// fitting nodes, GPU nodes win when the template prefers a GPU; ties are broken
// by most free RAM, then by name for determinism.
//
// RAM may be overcommitted: with Node.RAMOvercommit = r > 1 the reservations
// on a node may add up to r × its RAM capacity (models that are not in use
// are unloaded by the driver, e.g. Ollama's keep_alive and max loaded
// models), but every single deployment must still fit into the RAM capacity
// on its own. VRAM and disk are never overcommitted.
package scheduler

import (
	"fmt"
	"sort"
	"strings"
)

// Resources is a set of byte budgets.
type Resources struct {
	RAM  int64 `json:"ram_bytes"`
	VRAM int64 `json:"vram_bytes"`
	Disk int64 `json:"disk_bytes"`
}

// Sub returns r − o.
func (r Resources) Sub(o Resources) Resources {
	return Resources{RAM: r.RAM - o.RAM, VRAM: r.VRAM - o.VRAM, Disk: r.Disk - o.Disk}
}

// Add returns r + o.
func (r Resources) Add(o Resources) Resources {
	return Resources{RAM: r.RAM + o.RAM, VRAM: r.VRAM + o.VRAM, Disk: r.Disk + o.Disk}
}

// Driver is the state of one driver on a node.
type Driver struct {
	Name    string
	Healthy bool
}

// Node is the scheduler's view of a node.
type Node struct {
	ID       string
	Name     string
	Online   bool
	Revoked  bool
	Drivers  []Driver
	Capacity Resources // effective budget (see Capacity)
	Reserved Resources // sum of requirements of deployments on the node
	// DiskFree is the currently reported free disk space (0 = unknown).
	DiskFree int64
	HasGPU   bool
	// RAMOvercommit is the allowed ratio of reserved to available RAM
	// (values ≤ 1 mean no overcommit).
	RAMOvercommit float64
}

// Schedulable is the RAM budget reservations may use: capacity × ratio
// (ratio ≤ 1 means no overcommit).
func Schedulable(capacity int64, ratio float64) int64 {
	if ratio <= 1 || capacity <= 0 {
		return capacity
	}
	return int64(float64(capacity) * ratio)
}

// Request describes a deployment to place.
type Request struct {
	Driver       string
	Requirements Resources
	PrefersGPU   bool
	// NodeID forces a node (installer choice); it must still fit.
	NodeID string
}

// Candidate is the evaluation of one node.
type Candidate struct {
	NodeID   string    `json:"node_id"`
	NodeName string    `json:"node_name"`
	Fits     bool      `json:"fits"`
	Reasons  []string  `json:"reasons"`
	Free     Resources `json:"free"`
	GPU      bool      `json:"gpu"`
}

// Capacity derives the effective budget from admin limits, node ceilings and
// hardware: the first non-zero value per resource wins.
func Capacity(limits, ceilings, hardware Resources) Resources {
	pick := func(vs ...int64) int64 {
		for _, v := range vs {
			if v > 0 {
				return v
			}
		}
		return 0
	}
	return Resources{
		RAM:  pick(limits.RAM, ceilings.RAM, hardware.RAM),
		VRAM: pick(limits.VRAM, ceilings.VRAM, hardware.VRAM),
		Disk: pick(limits.Disk, ceilings.Disk, hardware.Disk),
	}
}

// Evaluate checks one node against the request.
func Evaluate(req Request, n Node) Candidate {
	budget := n.Capacity
	budget.RAM = Schedulable(n.Capacity.RAM, n.RAMOvercommit)
	c := Candidate{NodeID: n.ID, NodeName: n.Name, Free: budget.Sub(n.Reserved), GPU: n.HasGPU, Reasons: []string{}}
	add := func(format string, args ...any) { c.Reasons = append(c.Reasons, fmt.Sprintf(format, args...)) }
	if n.Revoked {
		add("node certificate revoked")
	}
	if !n.Online {
		add("node offline")
	}
	found := false
	for _, d := range n.Drivers {
		if d.Name == req.Driver {
			found = true
			if !d.Healthy {
				add("driver %s unhealthy", req.Driver)
			}
		}
	}
	if !found {
		add("driver %s not available", req.Driver)
	}
	r := req.Requirements
	switch {
	case budget.RAM != n.Capacity.RAM && r.RAM > n.Capacity.RAM:
		add("not enough RAM (needs %s, node has %s)", human(r.RAM), human(n.Capacity.RAM))
	case r.RAM > c.Free.RAM && budget.RAM != n.Capacity.RAM:
		add("not enough RAM (need %s, free %s of %s with %gx overcommit)", human(r.RAM), human(max0(c.Free.RAM)), human(budget.RAM), n.RAMOvercommit)
	case r.RAM > c.Free.RAM:
		add("not enough RAM (need %s, free %s of %s)", human(r.RAM), human(max0(c.Free.RAM)), human(n.Capacity.RAM))
	}
	if r.Disk > c.Free.Disk {
		add("not enough disk budget (need %s, free %s of %s)", human(r.Disk), human(max0(c.Free.Disk)), human(n.Capacity.Disk))
	} else if n.DiskFree > 0 && r.Disk > n.DiskFree {
		add("not enough free disk space (need %s, %s free on disk)", human(r.Disk), human(n.DiskFree))
	}
	if r.VRAM > 0 {
		switch {
		case !n.HasGPU:
			add("no GPU (template needs %s VRAM)", human(r.VRAM))
		case r.VRAM > c.Free.VRAM:
			add("not enough VRAM (need %s, free %s of %s)", human(r.VRAM), human(max0(c.Free.VRAM)), human(n.Capacity.VRAM))
		}
	}
	c.Fits = len(c.Reasons) == 0
	return c
}

// Plan evaluates all nodes and selects one. selected is "" when nothing fits
// (or the forced node does not fit). Candidates are sorted best first.
func Plan(req Request, nodes []Node) (selected string, cands []Candidate) {
	for _, n := range nodes {
		if req.NodeID != "" && n.ID != req.NodeID {
			continue
		}
		cands = append(cands, Evaluate(req, n))
	}
	if req.NodeID != "" && len(cands) == 0 {
		return "", []Candidate{{NodeID: req.NodeID, Reasons: []string{"unknown node"}}}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.Fits != b.Fits {
			return a.Fits
		}
		if req.PrefersGPU && a.GPU != b.GPU {
			return a.GPU
		}
		if a.Free.RAM != b.Free.RAM {
			return a.Free.RAM > b.Free.RAM
		}
		return a.NodeName < b.NodeName
	})
	if len(cands) > 0 && cands[0].Fits {
		selected = cands[0].NodeID
	}
	return selected, cands
}

// Reasons flattens candidate reasons as "node: reason; reason".
func Reasons(cands []Candidate) []string {
	var out []string
	for _, c := range cands {
		if !c.Fits {
			name := c.NodeName
			if name == "" {
				name = c.NodeID
			}
			out = append(out, name+": "+strings.Join(c.Reasons, "; "))
		}
	}
	if len(out) == 0 {
		out = []string{"no nodes enrolled"}
	}
	return out
}

func max0(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func human(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	v := float64(b) / float64(div)
	s := fmt.Sprintf("%.1f", v)
	s = strings.TrimSuffix(s, ".0")
	return s + string("KMGTP"[exp])
}
