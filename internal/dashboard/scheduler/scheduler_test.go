package scheduler

import (
	"strings"
	"testing"
)

const G = int64(1) << 30

func node(id string, ram, disk int64, opts ...func(*Node)) Node {
	n := Node{ID: id, Name: id, Online: true, Drivers: []Driver{{"ollama", true}, {"whispercpp", true}},
		Capacity: Resources{RAM: ram, Disk: disk}}
	for _, o := range opts {
		o(&n)
	}
	return n
}

func gpu(vram int64) func(*Node) {
	return func(n *Node) { n.HasGPU = true; n.Capacity.VRAM = vram }
}

func TestCapacity(t *testing.T) {
	got := Capacity(Resources{RAM: 8 * G}, Resources{RAM: 16 * G, Disk: 100 * G}, Resources{RAM: 32 * G, VRAM: 24 * G, Disk: 500 * G})
	want := Resources{RAM: 8 * G, VRAM: 24 * G, Disk: 100 * G}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestPlan(t *testing.T) {
	req := Request{Driver: "ollama", Requirements: Resources{RAM: 6 * G, Disk: 7 * G}}
	cases := []struct {
		name    string
		req     Request
		nodes   []Node
		want    string
		reasons []string // substrings expected in Reasons()
	}{
		{"most free RAM wins", req, []Node{node("a", 16*G, 100*G), node("b", 32*G, 100*G)}, "b", nil},
		{"reservations count", req, []Node{
			node("a", 16*G, 100*G),
			node("b", 32*G, 100*G, func(n *Node) { n.Reserved = Resources{RAM: 24 * G} }),
		}, "a", nil},
		{"offline and revoked skipped", req, []Node{
			node("a", 16*G, 100*G, func(n *Node) { n.Online = false }),
			node("b", 16*G, 100*G, func(n *Node) { n.Revoked = true }),
		}, "", []string{"a: node offline", "b: node certificate revoked"}},
		{"driver missing or unhealthy", Request{Driver: "whispercpp", Requirements: Resources{RAM: G, Disk: G}}, []Node{
			node("a", 16*G, 100*G, func(n *Node) { n.Drivers = []Driver{{"ollama", true}} }),
			node("b", 16*G, 100*G, func(n *Node) { n.Drivers = []Driver{{"whispercpp", false}} }),
		}, "", []string{"driver whispercpp not available", "driver whispercpp unhealthy"}},
		{"not enough RAM", req, []Node{node("a", 4*G, 100*G)}, "", []string{"not enough RAM (need 6G, free 4G of 4G)"}},
		{"overcommit allows more reservations", req, []Node{
			node("a", 16*G, 100*G, func(n *Node) { n.Reserved = Resources{RAM: 14 * G}; n.RAMOvercommit = 1.5 }),
		}, "a", nil},
		{"overcommit is bounded", req, []Node{
			node("a", 16*G, 100*G, func(n *Node) { n.Reserved = Resources{RAM: 20 * G}; n.RAMOvercommit = 1.5 }),
		}, "", []string{"free 4G of 24G with 1.5x overcommit"}},
		{"overcommit never fits a model larger than RAM", Request{Driver: "ollama", Requirements: Resources{RAM: 20 * G, Disk: G}}, []Node{
			node("a", 16*G, 100*G, func(n *Node) { n.RAMOvercommit = 2 }),
		}, "", []string{"needs 20G, node has 16G"}},
		{"disk budget", req, []Node{node("a", 16*G, 5*G)}, "", []string{"not enough disk budget"}},
		{"actual free disk", req, []Node{node("a", 16*G, 100*G, func(n *Node) { n.DiskFree = 3 * G })}, "", []string{"not enough free disk space"}},
		{"prefers gpu", Request{Driver: "ollama", Requirements: Resources{RAM: G, Disk: G}, PrefersGPU: true}, []Node{
			node("cpu", 64*G, 100*G), node("gpu", 16*G, 100*G, gpu(8*G)),
		}, "gpu", nil},
		{"no gpu preference: RAM wins", Request{Driver: "ollama", Requirements: Resources{RAM: G, Disk: G}}, []Node{
			node("cpu", 64*G, 100*G), node("gpu", 16*G, 100*G, gpu(8*G)),
		}, "cpu", nil},
		{"vram required", Request{Driver: "ollama", Requirements: Resources{RAM: G, Disk: G, VRAM: 12 * G}}, []Node{
			node("cpu", 64*G, 100*G), node("small", 16*G, 100*G, gpu(8*G)), node("big", 16*G, 100*G, gpu(24*G)),
		}, "big", []string{"cpu: no GPU", "small: not enough VRAM"}},
		{"explicit node", Request{Driver: "ollama", Requirements: req.Requirements, NodeID: "a"}, []Node{
			node("a", 16*G, 100*G), node("b", 64*G, 100*G),
		}, "a", nil},
		{"explicit node must fit", Request{Driver: "ollama", Requirements: req.Requirements, NodeID: "a"}, []Node{
			node("a", 2*G, 100*G), node("b", 64*G, 100*G),
		}, "", []string{"a: not enough RAM"}},
		{"explicit unknown node", Request{Driver: "ollama", NodeID: "zz"}, []Node{node("a", 2*G, 100*G)}, "", []string{"unknown node"}},
		{"no nodes", req, nil, "", []string{"no nodes enrolled"}},
		{"tie broken by name", req, []Node{node("b", 16*G, 100*G), node("a", 16*G, 100*G)}, "a", nil},
	}
	for _, c := range cases {
		got, cands := Plan(c.req, c.nodes)
		if got != c.want {
			t.Errorf("%s: selected %q want %q (%+v)", c.name, got, c.want, cands)
		}
		all := strings.Join(Reasons(cands), " | ")
		for _, r := range c.reasons {
			if !strings.Contains(all, r) {
				t.Errorf("%s: reasons %q missing %q", c.name, all, r)
			}
		}
		if got != "" && (len(cands) == 0 || cands[0].NodeID != got || !cands[0].Fits) {
			t.Errorf("%s: selected node must be the first fitting candidate", c.name)
		}
	}
}

func TestHuman(t *testing.T) {
	for in, want := range map[int64]string{512: "512B", 1536: "1.5K", 6 * G: "6G", 6*G + G/2: "6.5G"} {
		if got := human(in); got != want {
			t.Errorf("human(%d) = %s want %s", in, got, want)
		}
	}
}
