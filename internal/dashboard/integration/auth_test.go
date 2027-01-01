//go:build integration

package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

func TestHTTPAuthAndAuthz(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin := e.client()

	// Login needs CSRF header + Origin.
	bad := e.client()
	bad.csrf = false
	if st, _, _ := bad.do("POST", "/api/v1/auth/login", map[string]string{"email": adminEmail, "password": adminPassword}); st != 403 {
		t.Fatalf("login without CSRF: %d", st)
	}
	evil := e.client()
	evil.origin = "https://evil.example"
	if st, _, _ := evil.do("POST", "/api/v1/auth/login", map[string]string{"email": adminEmail, "password": adminPassword}); st != 403 {
		t.Fatalf("cross-origin login: %d", st)
	}
	if st, body, _ := admin.do("POST", "/api/v1/auth/login", map[string]string{"email": adminEmail, "password": "wrong password!!"}); st != 401 || body["code"] != "unauthorized" {
		t.Fatalf("wrong password: %d %v", st, body)
	}
	admin.login(adminEmail, adminPassword)

	// Create users of each role (password reset → must change).
	mk := func(email, role string) {
		if st, body, _ := admin.do("POST", "/api/v1/users", map[string]string{"email": email, "role": role, "password": "initial password 1"}); st != 201 {
			t.Fatalf("create %s: %d %v", email, st, body)
		}
	}
	mk("user@example.com", "user")
	mk("inst@example.com", "installer")

	user, inst := e.client(), e.client()
	user.login("user@example.com", "initial password 1")
	inst.login("inst@example.com", "initial password 1")

	cases := []struct {
		method, path      string
		admin, inst, user int
	}{
		{"GET", "/api/v1/users", 200, 200, 403},
		{"GET", "/api/v1/catalog", 200, 200, 403},
		{"POST", "/api/v1/catalog/reload", 200, 403, 403},
		{"GET", "/api/v1/catalog/drivers/ollama/schema", 200, 200, 403},
		{"GET", "/api/v1/nodes", 200, 200, 403},
		{"GET", "/api/v1/enroll-tokens", 200, 403, 403},
		{"GET", "/api/v1/audit", 200, 403, 403},
		{"GET", "/api/v1/usage", 200, 200, 200},
		{"GET", "/api/v1/usage?all=true", 200, 403, 403},
		{"GET", "/api/v1/api-keys?all=true", 200, 403, 403},
		{"GET", "/api/v1/settings", 200, 200, 200},
		{"GET", "/api/v1/deployments", 200, 200, 200},
		{"GET", "/api/v1/models", 200, 200, 200},
	}
	for _, c := range cases {
		for i, cl := range []*client{admin, inst, user} {
			want := []int{c.admin, c.inst, c.user}[i]
			if st, body, _ := cl.do(c.method, c.path, nil); st != want {
				t.Errorf("%s %s as %d: %d want %d (%v)", c.method, c.path, i, st, want, body)
			}
		}
	}
	// Installer user list is reduced.
	_, body, _ := inst.do("GET", "/api/v1/users", nil)
	for _, u := range body["users"].([]any) {
		if _, ok := u.(map[string]any)["role"]; ok {
			t.Fatal("installer sees roles in user list")
		}
	}

	// must_change_password after admin reset.
	_, body, _ = admin.do("GET", "/api/v1/users", nil)
	var userID string
	for _, u := range body["users"].([]any) {
		if u.(map[string]any)["email"] == "user@example.com" {
			userID = u.(map[string]any)["id"].(string)
		}
	}
	if st, _, _ := admin.do("PATCH", "/api/v1/users/"+userID, map[string]any{"password": "reset password 22"}); st != 200 {
		t.Fatal("reset failed")
	}
	if st, _, _ := user.do("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatal("password reset must revoke sessions")
	}
	user.login("user@example.com", "reset password 22")
	if st, body, _ := user.do("GET", "/api/v1/auth/me", nil); st != 200 || body["must_change_password"] != true {
		t.Fatalf("me: %d %v", st, body)
	}
	if st, _, _ := user.do("GET", "/api/v1/deployments", nil); st != 403 {
		t.Fatal("must_change_password not enforced")
	}
	if st, _, _ := user.do("POST", "/api/v1/auth/change-password", map[string]string{"current_password": "reset password 22", "new_password": "my own password 3"}); st != 204 {
		t.Fatal("change password failed")
	}
	if st, _, _ := user.do("GET", "/api/v1/deployments", nil); st != 200 {
		t.Fatal("still blocked after password change")
	}

	// Last admin protection.
	me := e.adminActor()
	if st, body, _ := admin.do("PATCH", "/api/v1/users/"+me.P.UserID, map[string]any{"role": "user"}); st != 409 {
		t.Fatalf("last admin demoted: %d %v", st, body)
	}

	// Key scope ∩ grants: two ready deployments, one granted to user.
	a := newAgent(t, e, e.enrollToken())
	a.connect()
	eventually(t, "online", func() bool { return e.core.Online(a.nodeID) })
	d1, err := e.core.CreateDeployment(ctx, me, core.DeploymentInput{TemplateID: "qwen3-0.6b", Grants: []string{userID}})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := e.core.CreateDeployment(ctx, me, core.DeploymentInput{TemplateID: "smollm2-135m"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{d1.ID, d2.ID} {
		ap := a.next().GetApply()
		a.status(d, modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY, ap.Revision)
	}
	eventually(t, "ready", func() bool {
		x, _ := e.store.Q().GetDeployment(ctx, d2.ID)
		return x.Phase() == "ready"
	})
	if st, body, _ := user.do("POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{"inference"}, "deployment_ids": []string{d2.ID}}); st != 400 {
		t.Fatalf("key for ungranted deployment: %d %v", st, body)
	}
	if st, _, _ := user.do("POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{"manage"}, "all_models": true}); st != 403 {
		t.Fatal("user created manage key")
	}
	st, body, _ := user.do("POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{"inference"}, "all_models": true})
	if st != 201 {
		t.Fatalf("key: %d %v", st, body)
	}
	k := &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}
	_, body, _ = k.do("GET", "/v1/models", nil)
	if data := body["data"].([]any); len(data) != 1 || data[0].(map[string]any)["id"] != d1.Slug {
		t.Fatalf("models via key: %v", body)
	}
	if st, _, _ := k.do("GET", "/api/v1/deployments", nil); st != 403 {
		t.Fatal("inference key used for management")
	}
	if st, _, _ := k.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); st != 403 {
		// Valid key without scope mcp: 403 insufficient_scope (401 is for invalid keys).
		t.Fatalf("inference key on MCP: want 403, got %d", st)
	}
	// Revoke grant → access gone immediately.
	if _, err := e.core.UpdateDeployment(ctx, me, d1.ID, core.DeploymentUpdate{Grants: &[]string{}}); err != nil {
		t.Fatal(err)
	}
	a.next()
	_, body, _ = k.do("GET", "/v1/models", nil)
	if len(body["data"].([]any)) != 0 {
		t.Fatalf("access after grant revocation: %v", body)
	}
	if st, _, _ := k.do("POST", "/v1/chat/completions", map[string]any{"model": d1.Slug, "messages": []any{map[string]any{"role": "user", "content": "x"}}}); st != 404 {
		t.Fatalf("chat after revocation: %d", st)
	}
	// Installer cannot edit admin's deployment, can see it.
	if st, _, _ := inst.do("PATCH", "/api/v1/deployments/"+d2.ID, map[string]any{"name": "x"}); st != 403 {
		t.Fatal("installer edited foreign deployment")
	}
	// Whisper filename conflict is rejected.
	if _, err := e.core.CreateDeployment(ctx, me, core.DeploymentInput{TemplateID: "whisper-tiny"}); err != nil {
		t.Fatal(err)
	}
	a.next()
	cm := &core.CustomModel{Driver: "whispercpp", Name: "dup", ModelRef: catalog.ModelRef{URL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-tiny-q5_1.bin", SHA256: strings.Repeat("a", 64), Filename: "ggml-tiny-q5_1.bin"},
		Capabilities: []catalog.Capability{catalog.CapSTT}}
	cm.Requirements.RAM, cm.Requirements.Disk = 1<<28, 1<<28
	if _, err := e.core.CreateDeployment(ctx, me, core.DeploymentInput{Custom: cm, Slug: "dup"}); err == nil || !strings.Contains(err.Error(), "custom models are disabled") {
		t.Fatalf("custom models must be off by default: %v", err)
	}
	set := e.core.Settings()
	set.AllowCustomModels = true
	if _, err := e.core.UpdateSettings(ctx, me, set); err != nil {
		t.Fatal(err)
	}
	if _, err := e.core.CreateDeployment(ctx, me, core.DeploymentInput{Custom: cm, Slug: "dup"}); err == nil || !strings.Contains(err.Error(), "different sha256") {
		t.Fatalf("whisper file name conflict not rejected: %v", err)
	}
}
