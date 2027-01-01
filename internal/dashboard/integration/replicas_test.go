//go:build integration

package integration

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

const (
	phaseReady   = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY
	phaseRemoved = modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_REMOVED
)

// twoNodes returns two connected agents.
func twoNodes(t *testing.T, e *env) (a, b *agent) {
	t.Helper()
	a, b = newAgent(t, e, e.enrollToken()), newAgent(t, e, e.enrollToken())
	for _, x := range []*agent{a, b} {
		x.connect()
		eventually(t, "online", func() bool { return e.core.Online(x.nodeID) })
	}
	return a, b
}

func (a *agent) heartbeat(models map[string]int64) {
	a.t.Helper()
	hb := &modelboxv1.Heartbeat{}
	for m, size := range models {
		hb.LoadedModels = append(hb.LoadedModels, &modelboxv1.LoadedModel{Driver: "ollama", Model: m, SizeBytes: size})
	}
	if err := a.stream.Send(&modelboxv1.AgentMessage{Msg: &modelboxv1.AgentMessage_Heartbeat{Heartbeat: hb}}); err != nil {
		a.t.Fatal(err)
	}
	eventually(a.t, "heartbeat stored", func() bool {
		n, err := a.e.store.Q().GetNode(context.Background(), a.nodeID)
		return err == nil && n.Usage.UpdatedAt != nil && len(n.LoadedModels) == len(models)
	})
}

func (e *env) get(id string) *store.Deployment {
	d, err := e.store.Q().GetDeployment(context.Background(), id)
	if err != nil {
		return nil
	}
	return d
}

// ready confirms the next Apply on every agent.
func (e *env) ready(d *store.Deployment, agents ...*agent) {
	e.t.Helper()
	for _, a := range agents {
		ap := a.next().GetApply()
		if ap == nil || ap.Deployment.Id != d.ID || ap.Revision != ap.Deployment.Revision {
			e.t.Fatalf("apply %+v", ap)
		}
		a.status(d.ID, phaseReady, ap.Revision)
		eventually(e.t, "replica ready", func() bool { return e.get(d.ID).Replica(a.nodeID).Phase == store.PhaseReady })
	}
}

func chatBody() map[string]any {
	return map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}}}
}

func (e *env) inferenceClient() *client {
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true})
	return &client{t: e.t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}
}

func TestReplicaRouting(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := twoNodes(t, e)
	d, err := e.core.CreateDeployment(ctx, e.adminActor(), core.DeploymentInput{TemplateID: "smollm2-135m", AvailableToAll: true,
		Replicas: []core.ReplicaInput{{NodeID: b.nodeID, Priority: 2}, {NodeID: a.nodeID, Priority: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if p := d.Primary(); p.NodeID != a.nodeID || len(d.Replicas) != 2 {
		t.Fatalf("replicas %+v", d.Replicas)
	}
	api := e.inferenceClient()
	chat := func() int {
		st, _, _ := api.do("POST", "/api/v1/models/"+d.Slug+"/chat", chatBody())
		return st
	}
	counts := func(wantA, wantB int32) {
		t.Helper()
		if ca, cb := a.chats.Swap(0), b.chats.Swap(0); ca != wantA || cb != wantB {
			t.Fatalf("requests a=%d b=%d, want %d/%d", ca, cb, wantA, wantB)
		}
	}
	if st := chat(); st != 503 {
		t.Fatalf("not ready: %d", st)
	}
	// The model is usable as soon as one node has it.
	e.ready(d, b)
	if st := chat(); st != 200 {
		t.Fatalf("one node ready: %d", st)
	}
	counts(0, 1)
	e.ready(d, a)
	chat()
	chat()
	counts(2, 0)

	// Parallel requests use both nodes (each processes one at a time).
	a.delay.Store(int64(300 * time.Millisecond))
	b.delay.Store(int64(300 * time.Millisecond))
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); chat() }()
	}
	wg.Wait()
	a.delay.Store(0)
	b.delay.Store(0)
	counts(1, 1)

	// The inference address of a dies while its control stream is still up:
	// the request moves on.
	a.infer.Close()
	if st := chat(); st != 200 {
		t.Fatalf("failover: %d", st)
	}
	counts(0, 1)

	// Plain users do not see nodes, installers and admins do.
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	_, v, _ := admin.do("GET", "/api/v1/deployments/"+d.ID, nil)
	if rs := v["replicas"].([]any); len(rs) != 2 || rs[0].(map[string]any)["node_id"] != a.nodeID || v["node_id"] != a.nodeID {
		t.Fatalf("view %v", v)
	}
	e.mkUser(admin, "plain@example.com", "user")
	plain := e.client()
	plain.login("plain@example.com", "initial password 1")
	st, v, _ := plain.do("GET", "/api/v1/deployments/"+d.ID, nil)
	if _, ok := v["replicas"]; st != 200 || ok || v["node_id"] != "" || v["node_name"] != nil {
		t.Fatalf("plain user's view: %d %v", st, v)
	}
}

// With RAM overcommit a node whose memory is used by other models is passed
// over.
func TestReplicaMemoryFallback(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := twoNodes(t, e)
	d, err := e.core.CreateDeployment(ctx, e.adminActor(), core.DeploymentInput{TemplateID: "qwen3-0.6b",
		Replicas: []core.ReplicaInput{{NodeID: a.nodeID}, {NodeID: b.nodeID}}})
	if err != nil {
		t.Fatal(err)
	}
	e.ready(d, a, b)
	api := e.inferenceClient()
	expect := func(what string, want *agent) {
		t.Helper()
		before := want.chats.Load()
		if st, body, _ := api.do("POST", "/api/v1/models/"+d.Slug+"/chat", chatBody()); st != 200 {
			t.Fatalf("%s: %d %v", what, st, body)
		}
		if want.chats.Load() != before+1 {
			t.Fatalf("%s: wrong node", what)
		}
	}
	full := map[string]int64{"gemma4:31b": 31 << 30} // of 32 GiB
	a.heartbeat(full)
	expect("overcommit off", a)
	for _, x := range []*agent{a, b} {
		if _, err := e.core.UpdateNode(ctx, e.adminActor(), x.nodeID, core.NodeUpdate{Limits: &store.Limits{RAMOvercommit: 2}}); err != nil {
			t.Fatal(err)
		}
	}
	expect("a full", b)
	a.heartbeat(map[string]int64{"gemma4:31b": 31 << 30, "qwen3:0.6b": 1 << 30})
	expect("loaded on a", a)
	time.Sleep(2100 * time.Millisecond) // the heartbeat is newer than the last request
	a.heartbeat(full)
	expect("a full again", b)
	b.heartbeat(full)
	a.heartbeat(map[string]int64{})
	expect("a empty", a)
}

func TestReplicaLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := twoNodes(t, e)
	act := e.adminActor()
	d, err := e.core.CreateDeployment(ctx, act, core.DeploymentInput{TemplateID: "smollm2-135m", NodeID: a.nodeID})
	if err != nil {
		t.Fatal(err)
	}
	e.ready(d, a)
	set := func(rs ...core.ReplicaInput) error {
		_, err := e.core.UpdateDeployment(ctx, act, d.ID, core.DeploymentUpdate{Replicas: &rs})
		return err
	}
	admin := e.client()
	admin.login(adminEmail, adminPassword)

	for _, bad := range []any{[]any{}, []any{map[string]any{"node_id": "x"}},
		[]any{map[string]any{"node_id": a.nodeID}, map[string]any{"node_id": a.nodeID}},
		[]any{map[string]any{"node_id": a.nodeID, "priority": 101}}} {
		if st, body, _ := admin.do("PATCH", "/api/v1/deployments/"+d.ID, map[string]any{"replicas": bad}); st != 400 {
			t.Errorf("%v: %d %v", bad, st, body)
		}
	}
	if st, body, _ := admin.do("PATCH", "/api/v1/deployments/"+d.ID, map[string]any{"replicas": []any{map[string]any{"node_id": store.NewID()}}}); st != 409 {
		t.Errorf("unknown node: %d %v", st, body)
	}
	st, body, _ := admin.do("POST", "/api/v1/deployments/plan", map[string]any{"deployment_id": d.ID})
	if st != 200 || len(body["candidates"].([]any)) != 2 {
		t.Fatalf("plan: %d %v", st, body)
	}
	for _, c := range body["candidates"].([]any) {
		if c.(map[string]any)["fits"] != true {
			t.Errorf("candidate %v", c)
		}
	}

	// Add b with the same priority, then make it the only one.
	if err := set(core.ReplicaInput{NodeID: a.nodeID, Priority: 1}, core.ReplicaInput{NodeID: b.nodeID, Priority: 1}); err != nil {
		t.Fatal(err)
	}
	e.ready(d, a, b)
	if err := set(core.ReplicaInput{NodeID: b.nodeID}); err != nil {
		t.Fatal(err)
	}
	if rm := a.next().GetRemove(); rm == nil || rm.DeploymentId != d.ID {
		t.Fatalf("remove %+v", rm)
	}
	b.next()
	now := e.get(d.ID)
	if now.Deleting || now.Phase() != store.PhaseReady || now.Primary().NodeID != b.nodeID || !now.Replica(a.nodeID).Deleting {
		t.Fatalf("after removing a: %+v", now.Replicas)
	}
	a.status(d.ID, phaseRemoved, 0)
	eventually(t, "replica gone", func() bool { return len(e.get(d.ID).Replicas) == 1 })

	// A replica taken back while it is being removed starts over.
	if err := set(core.ReplicaInput{NodeID: b.nodeID}, core.ReplicaInput{NodeID: a.nodeID}); err != nil {
		t.Fatal(err)
	}
	e.ready(d, a, b)
	_ = set(core.ReplicaInput{NodeID: b.nodeID})
	if err := set(core.ReplicaInput{NodeID: b.nodeID}, core.ReplicaInput{NodeID: a.nodeID}); err != nil {
		t.Fatal(err)
	}
	if r := e.get(d.ID).Replica(a.nodeID); r.Deleting || r.Phase != store.PhasePending {
		t.Fatalf("taken back: %+v", r)
	}
	a.next() // Remove
	// The agent had already removed it: it is applied again.
	a.next() // Apply
	a.status(d.ID, phaseRemoved, 0)
	if ap := a.next().GetApply(); ap == nil {
		t.Fatal("not applied again")
	}

	// Both nodes count the reservation.
	for _, x := range []*agent{a, b} {
		_, n, _ := admin.do("GET", "/api/v1/nodes/"+x.nodeID, nil)
		if n["deployment_count"] != float64(1) || n["reserved"].(map[string]any)["ram_bytes"].(float64) == 0 {
			t.Errorf("node %v", n)
		}
	}

	// Deleting one node keeps the deployment; the last one takes it along.
	if err := e.core.DeleteNode(ctx, act, a.nodeID, false); err == nil {
		t.Fatal("node with replica deleted without force")
	}
	if err := e.core.DeleteNode(ctx, act, a.nodeID, true); err != nil {
		t.Fatal(err)
	}
	if x := e.get(d.ID); x == nil || x.Deleting || len(x.Replicas) != 1 {
		t.Fatalf("after node deletion %+v", x)
	}
	if err := e.core.DeleteNode(ctx, act, b.nodeID, true); err != nil {
		t.Fatal(err)
	}
	if e.get(d.ID) != nil {
		t.Fatal("deployment without nodes survived")
	}
}

// Deleting a deployment waits for all its nodes; confirmations may race.
func TestReplicaDelete(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := twoNodes(t, e)
	for range 5 {
		d, err := e.core.CreateDeployment(ctx, e.adminActor(), core.DeploymentInput{TemplateID: "smollm2-135m",
			Replicas: []core.ReplicaInput{{NodeID: a.nodeID}, {NodeID: b.nodeID}}})
		if err != nil {
			t.Fatal(err)
		}
		e.ready(d, a, b)
		if _, gone, err := e.core.DeleteDeployment(ctx, e.adminActor(), d.ID, false); err != nil || gone {
			t.Fatal(gone, err)
		}
		for _, x := range []*agent{a, b} {
			if x.next().GetRemove() == nil {
				t.Fatal("no Remove")
			}
			x.status(d.ID, phaseRemoved, 0)
		}
		eventually(t, "deployment gone", func() bool { return e.get(d.ID) == nil })
	}
}

// The placement of existing deployments survives the schema change.
func TestReplicaMigration(t *testing.T) {
	ctx := context.Background()
	u := newDatabase(t)
	conn, err := pgx.Connect(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`)
	for _, v := range []string{"0001_init", "0002_usage_error_codes", "0003_api_key_model_rate_limits"} {
		sql, err := os.ReadFile(filepath.Join("..", "store", "migrations", v+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		exec(string(sql))
		exec(`INSERT INTO schema_migrations (version) VALUES ($1)`, v)
	}
	nodeID, ready, removing := store.NewID(), store.NewID(), store.NewID()
	exec(`INSERT INTO nodes (id, name) VALUES ($1, 'n1')`, nodeID)
	exec(`INSERT INTO deployments (id, slug, name, node_id, driver, template, revision, phase, progress_bytes, total_bytes, status_revision)
		VALUES ($1, 'm1', 'M1', $2, 'ollama', '{}', 7, 'ready', 5, 5, 7)`, ready, nodeID)
	exec(`INSERT INTO deployments (id, slug, name, node_id, driver, template, revision, phase, deleting)
		VALUES ($1, 'm2', 'M2', $2, 'ollama', '{}', 8, 'removing', true)`, removing, nodeID)
	conn.Close(ctx)

	st, err := store.Open(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d, err := st.Q().GetDeployment(ctx, ready)
	if err != nil {
		t.Fatal(err)
	}
	r := d.Primary()
	if len(d.Replicas) != 1 || r.NodeID != nodeID || r.NodeName != "n1" || r.Priority != 1 || r.Revision != 7 || r.StatusRevision != 7 ||
		r.ProgressBytes != 5 || d.Phase() != store.PhaseReady || r.StatusUpdatedAt.IsZero() {
		t.Fatalf("migrated %+v", d)
	}
	if d, err = st.Q().GetDeployment(ctx, removing); err != nil || !d.Deleting || !d.Primary().Deleting {
		t.Fatalf("migrated %+v %v", d, err)
	}
}
