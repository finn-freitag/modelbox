package ollama

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
)

// TestLiveOllama runs against a real Ollama server when
// MODELBOX_TEST_OLLAMA_URL is set (e.g. http://127.0.0.1:11434). It pulls
// smollm2:135m (~270 MB) with the catalog digest and removes it again.
func TestLiveOllama(t *testing.T) {
	u := os.Getenv("MODELBOX_TEST_OLLAMA_URL")
	if u == "" {
		t.Skip("MODELBOX_TEST_OLLAMA_URL not set")
	}
	d, err := NewWithConfig(drivers.Env{}, Config{URL: u, WarmUp: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	info, err := d.Probe(ctx)
	if err != nil || !info.Healthy {
		t.Fatalf("probe: %+v %v", info, err)
	}
	t.Logf("ollama %s", info.Version)
	dp := dep("smollm2:135m", digestA) // template digest
	var calls int
	var last [2]int64
	if err := d.Ensure(ctx, dp, func(done, total int64) { calls++; last = [2]int64{done, total} }); err != nil {
		t.Fatal(err)
	}
	t.Logf("progress calls=%d last=%v", calls, last)
	list, _ := d.List(ctx)
	t.Logf("installed: %+v", list)
	loaded, _ := d.Loaded(ctx)
	t.Logf("loaded: %+v", loaded)
	if err := d.Ensure(ctx, dep("smollm2:135m", digestB), nil); err == nil {
		t.Fatal("wrong digest accepted")
	} else {
		t.Logf("expected mismatch: %v", err)
	}
	if err := d.Remove(ctx, dp); err != nil {
		t.Fatal(err)
	}
}
