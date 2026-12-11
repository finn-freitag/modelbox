//go:build integration

package integration

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// sse opens GET /api/v1/events for c and returns the received lines; the
// channel is closed when the server ends the stream.
func (c *client) sse() (<-chan string, int) {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.base+"/api/v1/events", nil)
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, resp.StatusCode
	}
	lines := make(chan string, 1000)
	go func() {
		defer resp.Body.Close()
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	c.t.Cleanup(func() { resp.Body.Close() })
	return lines, 200
}

// streamEnds waits until the stream closes and fails if a line containing
// forbidden arrives first.
func streamEnds(t *testing.T, lines <-chan string, forbidden string, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return
			}
			if forbidden != "" && strings.Contains(l, forbidden) {
				t.Fatalf("stream delivered %q after revocation: %s", forbidden, l)
			}
		case <-deadline:
			t.Fatalf("event stream still open after %s", d)
		}
	}
}

func (e *env) mkUser(admin *client, email, role string) string {
	e.t.Helper()
	st, body, _ := admin.do("POST", "/api/v1/users", map[string]string{"email": email, "role": role, "password": "initial password 1"})
	if st != 201 {
		e.t.Fatalf("create %s: %d %v", email, st, body)
	}
	return body["id"].(string)
}

// M2 (regression for the auditor's TestPoCSSEAfterDisable): revoking access
// ends event streams: disable, demotion, logout, password reset, API key
// deletion, and – via periodic re-validation – sessions deleted behind
// core's back.
func TestSSERevocation(t *testing.T) {
	e := newEnv(t)
	ag := newAgent(t, e, e.enrollToken())
	ag.connect()
	eventually(t, "node online", func() bool { return e.core.Online(ag.nodeID) })
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	uid := e.mkUser(admin, "inst@example.com", "installer")
	rename := func(name string) {
		if st, b, _ := admin.do("PATCH", "/api/v1/nodes/"+ag.nodeID, map[string]any{"name": name}); st != 200 {
			t.Fatalf("node update %d %v", st, b)
		}
	}

	cases := []struct {
		name   string
		revoke func(inst *client)
	}{
		{"disable", func(*client) { admin.do("PATCH", "/api/v1/users/"+uid, map[string]any{"disabled": true}) }},
		{"demote", func(*client) { admin.do("PATCH", "/api/v1/users/"+uid, map[string]any{"role": "user"}) }},
		{"logout", func(inst *client) { inst.do("POST", "/api/v1/auth/logout", nil) }},
		{"session deleted (re-validation)", func(*client) {
			// Deletes the sessions without going through core, so only the
			// periodic re-validation can notice.
			_ = e.store.Q().DeleteUserSessions(context.Background(), uid, "")
		}},
		// Last: an admin reset sets must_change_password.
		{"password reset", func(*client) {
			admin.do("PATCH", "/api/v1/users/"+uid, map[string]any{"password": "reset password 22"})
		}},
	}
	for _, c := range cases {
		if st, b, _ := admin.do("PATCH", "/api/v1/users/"+uid, map[string]any{"disabled": false, "role": "installer"}); st != 200 {
			t.Fatalf("reset user: %d %v", st, b)
		}
		inst := e.client()
		inst.login("inst@example.com", "initial password 1")
		lines, st := inst.sse()
		if st != 200 {
			t.Fatalf("%s: events %d", c.name, st)
		}
		rename("visible-" + strings.ReplaceAll(c.name, " ", "-"))
		got := false
		for !got {
			select {
			case l := <-lines:
				got = strings.Contains(l, "visible-")
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: stream did not deliver the node event before revocation", c.name)
			}
		}
		c.revoke(inst)
		rename("secret-node-name")
		forbidden := "secret-node-name"
		if strings.Contains(c.name, "re-validation") {
			forbidden = "" // noticed at the next re-validation tick only
		}
		t.Log(c.name)
		streamEnds(t, lines, forbidden, 3*time.Second)
	}

	// API key stream: deleting the key ends it.
	admin.do("PATCH", "/api/v1/users/"+uid, map[string]any{"disabled": false, "role": "installer"})
	st, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "m", "scopes": []string{"manage"}})
	if st != 201 {
		t.Fatalf("key %d %v", st, body)
	}
	kc := &client{t: t, base: e.http.URL, hc: &http.Client{Timeout: 30 * time.Second}, bearer: body["secret"].(string)}
	lines, st := kc.sse()
	if st != 200 {
		t.Fatalf("key events %d", st)
	}
	if st, _, _ := admin.do("DELETE", "/api/v1/api-keys/"+body["api_key"].(map[string]any)["id"].(string), nil); st != 204 {
		t.Fatal("delete key")
	}
	rename("secret-after-key-delete")
	streamEnds(t, lines, "secret-after-key-delete", 3*time.Second)
}

// L8: concurrent event streams per user are capped.
func TestSSECapPerUser(t *testing.T) {
	e := newEnv(t)
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	for i := 0; i < e.core.Events.MaxPerUser; i++ {
		if _, st := admin.sse(); st != 200 {
			t.Fatalf("stream %d: %d", i, st)
		}
	}
	if _, st := admin.sse(); st != 429 {
		t.Fatalf("stream beyond the cap: %d, want 429", st)
	}
	other := e.client()
	other.login(adminEmail, adminPassword) // same user, other session: still capped per user
	if _, st := other.sse(); st != 429 {
		t.Fatalf("same user other session: %d, want 429", st)
	}
}

// L3 (regression for the auditor's TestPoCUserDeploymentViewLeak): plain
// users get a reduced deployment view in REST and SSE.
func TestUserDeploymentViewReduced(t *testing.T) {
	e := newEnv(t)
	ag := newAgent(t, e, e.enrollToken())
	ag.connect()
	eventually(t, "node online", func() bool { return e.core.Online(ag.nodeID) })
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	other := e.mkUser(admin, "u2@example.com", "user")
	me := e.mkUser(admin, "u1@example.com", "user")
	st, body, _ := admin.do("POST", "/api/v1/deployments", map[string]any{"template_id": "qwen3-0.6b", "grants": []string{other, me}})
	if st != 201 {
		t.Fatalf("%d %v", st, body)
	}
	depID := body["id"].(string)
	if body["node_id"] == "" || body["created_by_email"] != adminEmail || len(body["grants"].([]any)) != 2 {
		t.Fatalf("admin view reduced: %v", body)
	}
	u := e.client()
	u.login("u1@example.com", "initial password 1")
	check := func(where string, d map[string]any) {
		t.Helper()
		g := d["grants"].([]any)
		if d["node_id"] != "" || d["node_name"] != nil || d["created_by_email"] != nil || d["created_by"] != nil || len(g) != 1 || g[0] != me {
			t.Fatalf("%s: user view leaks: node_id=%v node_name=%v created_by=%v email=%v grants=%v", where, d["node_id"], d["node_name"], d["created_by"], d["created_by_email"], g)
		}
	}
	_, body, _ = u.do("GET", "/api/v1/deployments", nil)
	check("list", body["deployments"].([]any)[0].(map[string]any))
	_, body, _ = u.do("GET", "/api/v1/deployments/"+depID, nil)
	check("get", body)

	lines, st := u.sse()
	if st != 200 {
		t.Fatalf("events %d", st)
	}
	admin.do("PATCH", "/api/v1/deployments/"+depID, map[string]any{"name": "renamed"})
	deadline := time.After(3 * time.Second)
	for {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, "data: ") && strings.Contains(l, "renamed") {
				if strings.Contains(l, adminEmail) || strings.Contains(l, other) || strings.Contains(l, ag.nodeID) {
					t.Fatalf("SSE payload leaks: %s", l)
				}
				return
			}
		case <-deadline:
			t.Fatal("no deployment event")
		}
	}
}

// L4: a manage-scope API key cannot do sensitive account administration.
func TestManageKeyCannotEscalate(t *testing.T) {
	e := newEnv(t)
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	uid := e.mkUser(admin, "victim@example.com", "user")
	_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "auto", "scopes": []string{"manage"}})
	k := &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/users", map[string]string{"email": "evil@example.com", "role": "admin", "password": "evil password 123"}},
		{"POST", "/api/v1/users", map[string]string{"email": "evil2@example.com", "role": "user", "password": "evil password 123"}},
		{"PATCH", "/api/v1/users/" + uid, map[string]any{"role": "admin"}},
		{"PATCH", "/api/v1/users/" + uid, map[string]any{"password": "evil password 123"}},
		{"PUT", "/api/v1/settings", map[string]any{"allow_custom_models": true, "allow_url_fetch": true, "max_binary_input_bytes": 1 << 20}},
		{"POST", "/api/v1/api-keys", map[string]any{"name": "x", "scopes": []string{"inference"}, "all_models": true}},
		{"POST", "/api/v1/auth/change-password", map[string]string{"current_password": adminPassword, "new_password": "evil password 123"}},
		{"POST", "/api/v1/enroll-tokens", map[string]any{"name": "rogue"}},
		{"POST", "/api/v1/enroll-tokens", map[string]any{"name": "re-enroll", "node_id": uid}},
	} {
		if st, b, _ := k.do(c.method, c.path, c.body); st != 403 {
			t.Errorf("%s %s via manage key: %d %v", c.method, c.path, st, b)
		}
	}
	// Defensive actions stay possible.
	if st, b, _ := k.do("PATCH", "/api/v1/users/"+uid, map[string]any{"disabled": true}); st != 200 {
		t.Fatalf("disable via key: %d %v", st, b)
	}
	if st, _, _ := k.do("PATCH", "/api/v1/users/"+uid, map[string]any{"disabled": false}); st != 403 {
		t.Fatal("re-enable via key allowed")
	}
}

// L9: an admin password reset revokes the user's sessions and API keys; a
// self-service change keeps keys and the current session but ends others.
func TestPasswordChangeRevocation(t *testing.T) {
	e := newEnv(t)
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	uid := e.mkUser(admin, "u@example.com", "user")
	u1, u2 := e.client(), e.client()
	u1.login("u@example.com", "initial password 1")
	u2.login("u@example.com", "initial password 1")
	_, body, _ := u1.do("POST", "/api/v1/api-keys", map[string]any{"name": "k", "scopes": []string{"inference"}, "all_models": true})
	key := &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)}
	if st, _, _ := key.do("GET", "/v1/models", nil); st != 200 {
		t.Fatal("key does not work")
	}
	// Self-service change: current session and keys stay, other session ends.
	if st, _, _ := u1.do("POST", "/api/v1/auth/change-password", map[string]string{"current_password": "initial password 1", "new_password": "second password 22"}); st != 204 {
		t.Fatal("change password")
	}
	if st, _, _ := u1.do("GET", "/api/v1/auth/me", nil); st != 200 {
		t.Fatal("current session ended by own password change")
	}
	if st, _, _ := u2.do("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatal("other session survived the password change")
	}
	if st, _, _ := key.do("GET", "/v1/models", nil); st != 200 {
		t.Fatal("key revoked by self-service password change")
	}
	// Admin reset: sessions and keys revoked.
	if st, b, _ := admin.do("PATCH", "/api/v1/users/"+uid, map[string]any{"password": "reset password 333"}); st != 200 {
		t.Fatalf("reset %d %v", st, b)
	}
	if st, _, _ := u1.do("GET", "/api/v1/auth/me", nil); st != 401 {
		t.Fatal("session survived admin reset")
	}
	if st, _, _ := key.do("GET", "/v1/models", nil); st != 401 {
		t.Fatal("API key survived admin password reset")
	}
	ks, _ := e.store.Q().ListAPIKeys(context.Background(), uid)
	if len(ks) != 0 {
		t.Fatalf("%d keys left", len(ks))
	}
}
