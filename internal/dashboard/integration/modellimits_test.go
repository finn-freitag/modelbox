//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// One key can have different rate limits per model: a model's own limit
// replaces the key's limit and is counted separately; exceeding it answers
// HTTP 429 with Retry-After on every inference API.
func TestModelRateLimits(t *testing.T) {
	e := newEnv(t)
	_, d := readyDeployment(t, e, "smollm2-135m")
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	st, b, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true,
		"rate_limit_per_minute": 1, "model_rate_limits": map[string]int{d.ID: 3}})
	if st != 201 || b["api_key"].(map[string]any)["model_rate_limits"].(map[string]any)[d.ID].(float64) != 3 {
		t.Fatalf("create: %d %v", st, b)
	}
	id, secret := b["api_key"].(map[string]any)["id"].(string), b["secret"].(string)
	call := func(path string, body any) (*http.Response, map[string]any) {
		t.Helper()
		j, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", e.http.URL+path, bytes.NewReader(j))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}
	msgs := []any{map[string]any{"role": "user", "content": "x"}}
	chat := map[string]any{"model": d.Slug, "messages": msgs}
	// The model's limit (3) applies, not the key's (1).
	for i := 0; i < 3; i++ {
		if resp, out := call("/v1/chat/completions", chat); resp.StatusCode != 200 {
			t.Fatalf("request %d: %d %v", i, resp.StatusCode, out)
		}
	}
	limited := func(resp *http.Response, code any) {
		t.Helper()
		ra, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		if resp.StatusCode != http.StatusTooManyRequests || ra < 1 || ra > 60 || code != "rate_limited" {
			t.Fatalf("want 429 + Retry-After, got %d %q code %v", resp.StatusCode, resp.Header.Get("Retry-After"), code)
		}
	}
	resp, out := call("/v1/chat/completions", chat)
	limited(resp, out["error"].(map[string]any)["code"])
	// Large bodies get the 429 too, not a connection reset.
	big := map[string]any{"messages": []any{map[string]any{"role": "user", "content": string(bytes.Repeat([]byte("x"), 8<<20))}}}
	for i := 0; i < 5; i++ {
		resp, out = call("/api/v1/models/"+d.Slug+"/chat", big)
		limited(resp, out["code"])
	}

	// Other models use the key's own bucket (1/min), untouched so far.
	p, k, err := e.core.KeyPrincipal(t.Context(), secret)
	if err != nil {
		t.Fatal(err)
	}
	other := core.Model{D: &store.Deployment{ID: store.NewID(), Slug: "other"}}
	if err := e.gw.RateLimit(p, other, k.RateLimitPerMinute); err != nil {
		t.Fatalf("other model: %v", err)
	}
	if err := e.gw.RateLimit(p, other, k.RateLimitPerMinute); err == nil {
		t.Fatal("other model: key limit not enforced")
	}
	// Web sessions ignore key limits.
	if err := e.gw.RateLimit(&authz.Principal{UserID: p.UserID, Role: p.Role}, core.Model{D: d}, nil); err != nil {
		t.Fatalf("session: %v", err)
	}

	limits := func(b map[string]any) map[string]any {
		return b["api_key"].(map[string]any)["model_rate_limits"].(map[string]any)
	}
	// Absent = unchanged; a new value applies immediately; {} clears.
	if st, b, _ := admin.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"name": "k2"}); st != 200 || limits(b)[d.ID].(float64) != 3 {
		t.Fatalf("rename: %d %v", st, b)
	}
	if st, b, _ := admin.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"model_rate_limits": map[string]int{d.ID: 50}}); st != 200 || limits(b)[d.ID].(float64) != 50 {
		t.Fatalf("raise: %d %v", st, b)
	}
	if resp, out := call("/v1/chat/completions", chat); resp.StatusCode != 200 {
		t.Fatalf("after raise: %d %v", resp.StatusCode, out)
	}
	for _, m := range []map[string]int{{d.ID: 0}, {d.ID: 100001}, {store.NewID(): 5}, {"nope": 5}} {
		if st, b, _ := admin.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"model_rate_limits": m}); st != 400 {
			t.Fatalf("limits %v: %d %v", m, st, b)
		}
	}
	if st, b, _ := admin.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"model_rate_limits": map[string]int{}}); st != 200 || len(limits(b)) != 0 {
		t.Fatalf("clear: %d %v", st, b)
	}
}

// Non-admins may set model limits only up to the default, but keep values an
// admin raised; limits of models that are gone are dropped on edit.
func TestModelRateLimitsNonAdmin(t *testing.T) {
	e := newEnv(t)
	_, d := readyDeployment(t, e, "smollm2-135m")
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	if st, b, _ := admin.do("PATCH", "/api/v1/deployments/"+d.ID, map[string]any{"available_to_all": true}); st != 200 {
		t.Fatalf("share: %d %v", st, b)
	}
	e.mkUser(admin, "u@example.com", "user")
	u := e.client()
	u.login("u@example.com", "initial password 1")
	mk := func(n int) (int, map[string]any) {
		st, b, _ := u.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true,
			"model_rate_limits": map[string]int{d.ID: n}})
		return st, b
	}
	if st, b := mk(121); st != 400 {
		t.Fatalf("above default: %d %v", st, b)
	}
	st, b := mk(120)
	if st != 201 {
		t.Fatalf("at default: %d %v", st, b)
	}
	path := "/api/v1/api-keys/" + b["api_key"].(map[string]any)["id"].(string)
	raised := map[string]any{"rate_limit_per_minute": 500, "model_rate_limits": map[string]int{d.ID: 900}}
	if st, b, _ := admin.do("PATCH", path, raised); st != 200 {
		t.Fatalf("admin raises: %d %v", st, b)
	}
	if st, b, _ := u.do("PATCH", path, raised); st != 200 {
		t.Fatalf("user keeps raised limits: %d %v", st, b)
	}
	if st, b, _ := u.do("PATCH", path, map[string]any{"model_rate_limits": map[string]int{d.ID: 901}}); st != 400 {
		t.Fatalf("user raises: %d %v", st, b)
	}
	if st, b, _ := admin.do("PATCH", "/api/v1/deployments/"+d.ID, map[string]any{"available_to_all": false}); st != 200 {
		t.Fatalf("unshare: %d %v", st, b)
	}
	st, b, _ = u.do("PATCH", path, raised)
	if st != 200 || len(b["api_key"].(map[string]any)["model_rate_limits"].(map[string]any)) != 0 {
		t.Fatalf("unusable model limit not dropped: %d %v", st, b)
	}
}
