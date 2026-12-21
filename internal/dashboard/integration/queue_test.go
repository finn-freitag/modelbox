//go:build integration

package integration

import (
	"net/http"
	"sync"
	"testing"
	"time"
)

// The gateway sends at most num_parallel+1 requests to a model's node and
// queues the rest; every queued request completes and the load is reported.
func TestModelQueue(t *testing.T) {
	e := newEnv(t)
	a, d := readyDeployment(t, e, "smollm2-135m")
	a.delay.Store(int64(150 * time.Millisecond))
	admin := e.client()
	admin.login(adminEmail, adminPassword)
	var keys []*client
	for _, n := range []string{"a", "b"} {
		_, body, _ := admin.do("POST", "/api/v1/api-keys", map[string]any{"name": n, "scopes": []string{"inference"}, "all_models": true})
		keys = append(keys, &client{t: t, base: e.http.URL, hc: http.DefaultClient, bearer: body["secret"].(string)})
	}
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := 0; i < 8; i++ {
		k := keys[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, _, _ := k.do("POST", "/api/v1/models/"+d.Slug+"/chat", map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}}})
			codes <- st
		}()
	}
	sawQueue := false
	for i := 0; i < 40 && !sawQueue; i++ {
		_, b, _ := admin.do("GET", "/api/v1/deployments/"+d.ID, nil)
		if l, ok := b["load"].(map[string]any); ok && l["queued"].(float64) > 0 {
			sawQueue = true
		}
		time.Sleep(20 * time.Millisecond)
	}
	wg.Wait()
	close(codes)
	for st := range codes {
		if st != 200 {
			t.Errorf("status %d", st)
		}
	}
	// The fake node reports no num_parallel: 1 + 1 slots.
	if m := a.maxActive.Load(); m > 2 {
		t.Fatalf("node saw %d concurrent requests, want ≤ 2", m)
	}
	if !sawQueue {
		t.Fatal("deployment load never showed queued requests")
	}
}
