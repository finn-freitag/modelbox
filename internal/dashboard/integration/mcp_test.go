//go:build integration

package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

type authRT struct{ key string }

func (a authRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.key)
	return http.DefaultTransport.RoundTrip(r)
}

// TestMCP drives the aggregate and per-model MCP endpoints with the SDK client.
func TestMCP(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := newAgent(t, e, e.enrollToken())
	a.connect()
	eventually(t, "online", func() bool { return e.core.Online(a.nodeID) })
	d, err := e.core.CreateDeployment(ctx, e.adminActor(), core.DeploymentInput{TemplateID: "qwen3-0.6b"})
	if err != nil {
		t.Fatal(err)
	}
	ap := a.next().GetApply()
	a.status(d.ID, modelboxv1.DeploymentPhase_DEPLOYMENT_PHASE_READY, ap.Revision)
	eventually(t, "ready", func() bool { x, _ := e.store.Q().GetDeployment(ctx, d.ID); return x.Phase() == "ready" })

	admin := e.client()
	admin.login(adminEmail, adminPassword)
	_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": "mcp", "scopes": []string{"mcp"}, "all_models": true})
	key := body["secret"].(string)

	// Unknown / inaccessible model: 404 like the other APIs, not the SDK's 400.
	nreq, _ := http.NewRequest("POST", e.http.URL+"/mcp/no-such-model", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	nreq.Header.Set("Content-Type", "application/json")
	nreq.Header.Set("Accept", "application/json, text/event-stream")
	nresp, err := (&http.Client{Transport: authRT{key}}).Do(nreq)
	if err != nil {
		t.Fatal(err)
	}
	nresp.Body.Close()
	if nresp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown slug: status %d", nresp.StatusCode)
	}

	for _, ep := range []string{"/mcp", "/mcp/" + d.Slug} {
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: e.http.URL + ep, HTTPClient: &http.Client{Transport: authRT{key}},
			DisableStandaloneSSE: true, MaxRetries: -1}, nil)
		if err != nil {
			t.Fatalf("%s: connect: %v", ep, err)
		}
		tools, err := sess.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("%s: list tools: %v", ep, err)
		}
		var names []string
		for _, tl := range tools.Tools {
			names = append(names, tl.Name)
		}
		got := strings.Join(names, ",")
		args := map[string]any{"prompt": "hi", "options": map[string]any{"temperature": 0.1}}
		if ep == "/mcp" {
			if !strings.Contains(got, "list_models") || !strings.Contains(got, "chat") {
				t.Fatalf("aggregate tools %s", got)
			}
			args["model"] = d.Slug
		} else if got != "chat" {
			t.Fatalf("per-model tools %s", got)
		}
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "chat", Arguments: args})
		if err != nil {
			t.Fatalf("%s: call: %v", ep, err)
		}
		if res.IsError || res.Content[0].(*mcp.TextContent).Text != "Hello" {
			t.Fatalf("%s: result %+v", ep, res.Content[0])
		}
		res, _ = sess.CallTool(ctx, &mcp.CallToolParams{Name: "chat", Arguments: map[string]any{"prompt": "hi", "model": d.Slug, "options": map[string]any{"num_ctx": 99999999}}})
		if res == nil || !res.IsError {
			t.Fatalf("%s: out-of-bounds option not reported as tool error", ep)
		}
		sess.Close()
	}

	// Foreign Origin and missing key are rejected.
	req, _ := http.NewRequest("POST", e.http.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != 403 {
		t.Fatalf("foreign origin: %d", resp.StatusCode)
	}
	resp.Body.Close()
	req, _ = http.NewRequest("POST", e.http.URL+"/mcp", strings.NewReader(`{}`))
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("no key: %d", resp.StatusCode)
	}
	resp.Body.Close()
}
