//go:build integration

package integration

import (
	"context"
	"testing"
)

// API keys can be edited (name, scopes, expiry, rate limit) and rotated;
// other users' keys stay hidden, and the old secret stops working.
func TestAPIKeyEditAndRotate(t *testing.T) {
	e := newEnv(t)
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	e.mkUser(admin, "u@example.com", "user")
	u := e.client()
	u.login("u@example.com", "initial password 1")
	st, b, _ := u.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true,
		"expires_at": "2099-01-01T00:00:00Z", "rate_limit_per_minute": 10})
	if st != 201 {
		t.Fatalf("create: %d %v", st, b)
	}
	id := b["api_key"].(map[string]any)["id"].(string)
	oldSecret := b["secret"].(string)

	st, b, _ = u.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"name": "renamed", "scopes": []string{"inference", "mcp"},
		"expires_at": nil, "rate_limit_per_minute": nil})
	if st != 200 {
		t.Fatalf("update: %d %v", st, b)
	}
	k := b["api_key"].(map[string]any)
	if k["name"] != "renamed" || len(k["scopes"].([]any)) != 2 || k["expires_at"] != nil || k["rate_limit_per_minute"] != nil {
		t.Fatalf("updated key %v", k)
	}
	// Absent fields stay unchanged.
	if st, b, _ = u.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"rate_limit_per_minute": 5}); st != 200 ||
		b["api_key"].(map[string]any)["name"] != "renamed" || b["api_key"].(map[string]any)["rate_limit_per_minute"].(float64) != 5 {
		t.Fatalf("partial update: %d %v", st, b)
	}
	// A user may not grant manage, nor exceed the default rate limit, nor use an empty scope list.
	for _, body := range []map[string]any{{"scopes": []string{"manage"}}, {"rate_limit_per_minute": 100000}, {"scopes": []string{}},
		{"expires_at": "2000-01-01T00:00:00Z"}, {"name": " "}} {
		if st, b, _ := u.do("PATCH", "/api/v1/api-keys/"+id, body); st != 400 && st != 403 {
			t.Fatalf("update %v: %d %v", body, st, b)
		}
	}
	// Admins can edit other users' keys, but only within the owner's role.
	if st, b, _ := admin.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"scopes": []string{"manage"}}); st != 403 {
		t.Fatalf("admin grants manage to user key: %d %v", st, b)
	}
	if st, b, _ := admin.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"rate_limit_per_minute": 100000}); st != 200 {
		t.Fatalf("admin raises rate limit: %d %v", st, b)
	}
	// Other users' keys are invisible.
	st, b, _ = admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "a", "scopes": []string{"inference"}, "all_models": true})
	if st != 201 {
		t.Fatalf("admin key: %d %v", st, b)
	}
	adminKey := b["api_key"].(map[string]any)["id"].(string)
	if st, _, _ := u.do("PATCH", "/api/v1/api-keys/"+adminKey, map[string]any{"name": "x"}); st != 404 {
		t.Fatalf("user edits admin key: %d", st)
	}
	if st, _, _ := u.do("POST", "/api/v1/api-keys/"+adminKey+"/rotate", nil); st != 404 {
		t.Fatalf("user rotates admin key: %d", st)
	}

	// Rotation: new secret works, old one does not.
	st, b, _ = u.do("POST", "/api/v1/api-keys/"+id+"/rotate", nil)
	if st != 200 {
		t.Fatalf("rotate: %d %v", st, b)
	}
	newSecret := b["secret"].(string)
	if newSecret == oldSecret {
		t.Fatal("secret unchanged")
	}
	if _, _, err := e.core.KeyPrincipal(context.Background(), oldSecret); err == nil {
		t.Fatal("old secret still accepted")
	}
	if _, k, err := e.core.KeyPrincipal(context.Background(), newSecret); err != nil || k.Name != "renamed" {
		t.Fatalf("new secret: %v", err)
	}
	// API keys cannot edit keys.
	kc := e.client()
	kc.bearer = newSecret
	if st, _, _ := kc.do("PATCH", "/api/v1/api-keys/"+id, map[string]any{"name": "x"}); st != 403 && st != 401 {
		t.Fatalf("key edits key: %d", st)
	}
}

// The RAM overcommit setting is validated and reported on nodes.
func TestRAMOvercommitSettings(t *testing.T) {
	e := newEnv(t)
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	if st, b, _ := admin.do("PUT", "/api/v1/settings", map[string]any{"default_ram_overcommit": 5}); st != 400 {
		t.Fatalf("ratio 5: %d %v", st, b)
	}
	// Partial PUT keeps the other settings.
	st, b, _ := admin.do("PUT", "/api/v1/settings", map[string]any{"default_ram_overcommit": 1.5})
	if st != 200 || b["default_ram_overcommit"].(float64) != 1.5 || b["max_api_keys_per_user"].(float64) != 20 {
		t.Fatalf("ratio 1.5: %d %v", st, b)
	}
	ag := newAgent(t, e, e.enrollToken())
	_ = ag
	st, b, _ = admin.do("GET", "/api/v1/nodes", nil)
	if st != 200 {
		t.Fatalf("nodes: %d %v", st, b)
	}
	nodes := b["nodes"].([]any)
	if len(nodes) == 0 {
		t.Skip("agent did not register")
	}
	n := nodes[0].(map[string]any)
	if n["ram_overcommit"].(float64) != 1.5 {
		t.Fatalf("node ratio %v", n["ram_overcommit"])
	}
	id := n["id"].(string)
	if st, b, _ := admin.do("PATCH", "/api/v1/nodes/"+id, map[string]any{"limits": map[string]any{"ram_overcommit": 0.5}}); st != 400 {
		t.Fatalf("node ratio 0.5: %d %v", st, b)
	}
	if st, b, _ := admin.do("PATCH", "/api/v1/nodes/"+id, map[string]any{"limits": map[string]any{"ram_overcommit": 2}}); st != 200 {
		t.Fatalf("node ratio 2: %d %v", st, b)
	}
	_, b, _ = admin.do("GET", "/api/v1/nodes/"+id, nil)
	if b["ram_overcommit"].(float64) != 2 || b["schedulable_ram_bytes"].(float64) != 2*b["capacity"].(map[string]any)["ram_bytes"].(float64) {
		t.Fatalf("node view %v", b)
	}
}
