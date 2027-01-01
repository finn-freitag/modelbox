//go:build integration

package integration

import (
	"context"
	"net/http"
	"testing"

	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// readyDeployment deploys a template on a fresh fake agent and reports READY.
func readyDeployment(t *testing.T, e *env, templateID string) (*agent, *store.Deployment) {
	t.Helper()
	a := newAgent(t, e, e.enrollToken())
	a.connect()
	eventually(t, "online", func() bool { return e.core.Online(a.nodeID) })
	return a, deployReady(t, e, a, templateID)
}

// deployReady deploys a template on a and waits until it is ready.
func deployReady(t *testing.T, e *env, a *agent, templateID string) *store.Deployment {
	t.Helper()
	d, err := e.core.CreateDeployment(context.Background(), e.adminActor(), core.DeploymentInput{TemplateID: templateID})
	if err != nil {
		t.Fatal(err)
	}
	ap := a.next().GetApply()
	a.status(d.ID, modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY, ap.Revision)
	eventually(t, "ready", func() bool {
		x, _ := e.store.Q().GetDeployment(context.Background(), d.ID)
		return x.Phase() == "ready"
	})
	return d
}

// M4: load-time options and keep_alive are deployment-level: rejected per
// request unless the deployment marks them adjustable; keep_alive -1 never.
func TestDeploymentLevelOptions(t *testing.T) {
	e := newEnv(t)
	a, d := readyDeployment(t, e, "smollm2-135m")
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true})
	k := &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}
	chat := func(opts map[string]any) (int, map[string]any) {
		st, b, _ := k.do("POST", "/api/v1/models/"+d.Slug+"/chat", map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}}, "options": opts})
		return st, b
	}
	for _, opts := range []map[string]any{{"num_ctx": 4096}, {"num_batch": 64}, {"num_gpu": 0}, {"use_mmap": false}, {"keep_alive": -1}, {"keep_alive": "1h"}} {
		if st, b := chat(opts); st != 400 || b["code"] != "invalid_option" {
			t.Errorf("%v: %d %v", opts, st, b)
		}
	}
	// The effective value is accepted (SDKs that echo defaults keep working).
	if st, b := chat(map[string]any{"num_ctx": 2048}); st != 200 {
		t.Fatalf("effective num_ctx rejected: %d %v", st, b)
	}
	// OpenAI surface too.
	st, b, _ := k.do("POST", "/v1/chat/completions", map[string]any{"model": d.Slug, "messages": []any{map[string]any{"role": "user", "content": "x"}}, "options": map[string]any{"num_ctx": 8192}})
	if st != 400 {
		t.Fatalf("/v1 num_ctx: %d %v", st, b)
	}
	// Schema: num_ctx is const, keep_alive const.
	_, sch, _ := k.do("GET", "/api/v1/models/"+d.Slug+"/schema", nil)
	props := sch["properties"].(map[string]any)
	if props["num_ctx"].(map[string]any)["const"] != 2048.0 || props["keep_alive"].(map[string]any)["const"] == nil {
		t.Fatalf("schema: num_ctx=%v keep_alive=%v", props["num_ctx"], props["keep_alive"])
	}

	// Installer marks num_ctx and keep_alive adjustable (bounded).
	st, b, _ = admin.do("PATCH", "/api/v1/deployments/"+d.ID, map[string]any{"limits": map[string]any{
		"num_ctx": map[string]any{"max": 4096, "adjustable": true}, "keep_alive": map[string]any{"max": 600, "adjustable": true}}})
	if st != 200 {
		t.Fatalf("set adjustable: %d %v", st, b)
	}
	a.next() // Apply
	if st, b := chat(map[string]any{"num_ctx": 4096, "keep_alive": "5m"}); st != 200 {
		t.Fatalf("adjustable num_ctx: %d %v", st, b)
	}
	last := a.lastReq.Load().(map[string]any)
	if last["options"].(map[string]any)["num_ctx"] != 4096.0 || last["keep_alive"] != "5m" {
		t.Fatalf("forwarded body: %v", last)
	}
	for _, opts := range []map[string]any{{"num_ctx": 8192}, {"keep_alive": -1}, {"keep_alive": "1h"}} {
		if st, b := chat(opts); st != 400 {
			t.Errorf("adjustable but out of bounds %v: %d %v", opts, st, b)
		}
	}
	_, sch, _ = k.do("GET", "/api/v1/models/"+d.Slug+"/schema", nil)
	nc := sch["properties"].(map[string]any)["num_ctx"].(map[string]any)
	if nc["maximum"] != 4096.0 || nc["x-modelbox-adjustable"] != true {
		t.Fatalf("adjustable schema: %v", nc)
	}
	// adjustable is only valid on deployment-level options.
	if st, b, _ := admin.do("PATCH", "/api/v1/deployments/"+d.ID, map[string]any{"limits": map[string]any{"temperature": map[string]any{"adjustable": true}}}); st != 400 {
		t.Fatalf("adjustable temperature: %d %v", st, b)
	}
}

// L8 + leftovers: per-key concurrency, session rate limits, last_used_at on
// any authenticated use.
func TestInferenceLimitsAndKeyUse(t *testing.T) {
	e := newEnv(t)
	_, d := readyDeployment(t, e, "smollm2-135m")
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true})
	keyID := body["api_key"].(map[string]any)["id"].(string)
	k := &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}

	// last_used_at after a plain model listing.
	if st, _, _ := k.do("GET", "/v1/models", nil); st != 200 {
		t.Fatal("models")
	}
	gwUsageFlush(e)
	kk, _ := e.store.Q().GetAPIKey(context.Background(), keyID)
	if kk.LastUsedAt == nil {
		t.Fatal("last_used_at not set by GET /v1/models")
	}

	// Defaults: 120/min and 4 concurrent.
	s := e.core.Settings()
	if s.DefaultRateLimitPerMinute != 120 || s.DefaultConcurrencyPerKey != 4 {
		t.Fatalf("default settings %+v", s)
	}
	s.DefaultConcurrencyPerKey, s.DefaultRateLimitPerMinute = 1, 3
	if _, err := e.core.UpdateSettings(context.Background(), e.adminActor(), s); err != nil {
		t.Fatal(err)
	}
	p, _, err := e.core.KeyPrincipal(context.Background(), k.bearer)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := e.gw.Acquire(p)
	if err != nil {
		t.Fatal(err)
	}
	st, b, _ := k.do("POST", "/v1/chat/completions", map[string]any{"model": d.Slug, "messages": []any{map[string]any{"role": "user", "content": "x"}}})
	if st != 429 {
		t.Fatalf("second concurrent request: %d %v", st, b)
	}
	rel()
	// Web sessions are rate limited per user too (3/min).
	codes := []int{}
	for i := 0; i < 4; i++ {
		st, _, _ := admin.do("POST", "/api/v1/models/"+d.Slug+"/chat", map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}}})
		codes = append(codes, st)
	}
	if codes[0] != 200 || codes[3] != 429 {
		t.Fatalf("session rate limit: %v", codes)
	}
}
