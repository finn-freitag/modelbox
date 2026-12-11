//go:build integration

package integration

import (
	"context"
	"testing"
)

// L8 residual: non-admins cannot raise their key's rate limit above the
// default, keys per user are capped, and concurrency is limited per user
// across keys.
func TestKeyCreationAndUserLimits(t *testing.T) {
	e := newEnv(t)
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	e.mkUser(admin, "u@example.com", "user")
	u := e.client()
	u.login("u@example.com", "initial password 1")
	mk := func(rate any) (int, map[string]any) {
		body := map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true}
		if rate != nil {
			body["rate_limit_per_minute"] = rate
		}
		st, b, _ := u.do("POST", "/api/v1/api-keys", body)
		return st, b
	}
	if st, b := mk(100000); st != 400 {
		t.Fatalf("user key above default rate: %d %v", st, b)
	}
	if st, b := mk(60); st != 201 {
		t.Fatalf("user key below default rate: %d %v", st, b)
	}
	// Admins may exceed the default.
	if st, b, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "a", "scopes": []string{"inference"}, "all_models": true, "rate_limit_per_minute": 100000}); st != 201 {
		t.Fatalf("admin key: %d %v", st, b)
	}
	s := e.core.Settings()
	if s.MaxAPIKeysPerUser != 20 || s.MaxConcurrencyPerUser != 8 {
		t.Fatalf("defaults %+v", s)
	}
	s.MaxAPIKeysPerUser, s.MaxConcurrencyPerUser = 2, 1
	if _, err := e.core.UpdateSettings(context.Background(), e.adminActor(), s); err != nil {
		t.Fatal(err)
	}
	var secrets []string
	st, b := mk(nil)
	if st != 201 {
		t.Fatalf("second key: %d %v", st, b)
	}
	secrets = append(secrets, b["secret"].(string))
	if st, b := mk(nil); st != 409 {
		t.Fatalf("third key: %d %v", st, b)
	}
	// Per-user concurrency across different keys.
	p1, _, err := e.core.KeyPrincipal(context.Background(), secrets[0])
	if err != nil {
		t.Fatal(err)
	}
	rel, err := e.gw.Acquire(p1)
	if err != nil {
		t.Fatal(err)
	}
	p2 := *p1
	k2 := *p1.Key
	k2.ID = "other-key"
	p2.Key = &k2
	if _, err := e.gw.Acquire(&p2); err == nil {
		t.Fatal("second key of the same user got a slot beyond the per-user limit")
	}
	rel()
	if r2, err := e.gw.Acquire(&p2); err != nil {
		t.Fatalf("after release: %v", err)
	} else {
		r2()
	}
}
