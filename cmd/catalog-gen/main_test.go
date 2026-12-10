package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const tpl = `id: tiny-chat
name: Tiny chat
license: MIT
capabilities: [chat]
driver: ollama
model_ref: { name: "smollm2:135m" }
requirements: { ram: 512M, disk: 300M }
`

func TestRun(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "catalog.json")
	if err := os.WriteFile(filepath.Join(dir, "tiny-chat.yaml"), []byte(tpl), 0o644); err != nil {
		t.Fatal(err)
	}
	clock := func(ts string) func() time.Time {
		return func() time.Time { v, _ := time.Parse(time.RFC3339, ts); return v }
	}
	args := []string{"-dir", dir, "-out", out}

	if err := run(append(args, "-check"), io.Discard, clock("2026-01-01T00:00:00Z")); !errors.Is(err, errStale) {
		t.Fatalf("check without output: %v", err)
	}
	if err := run(args, io.Discard, clock("2026-01-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(out)
	if !strings.Contains(string(first), `"generated_at": "2026-01-01T00:00:00Z"`) {
		t.Fatalf("unexpected output:\n%s", first)
	}
	// Unchanged content keeps generated_at, so output is byte-identical.
	if err := run(args, io.Discard, clock("2026-06-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if second, _ := os.ReadFile(out); string(second) != string(first) {
		t.Fatal("output changed although templates did not")
	}
	if err := run(append(args, "-check"), io.Discard, clock("2026-06-01T00:00:00Z")); err != nil {
		t.Fatalf("check: %v", err)
	}

	// Changed template → stale; regenerating bumps generated_at.
	if err := os.WriteFile(filepath.Join(dir, "tiny-chat.yaml"), []byte(strings.Replace(tpl, "Tiny chat", "Tiny chat 2", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(append(args, "-check"), io.Discard, clock("2026-06-01T00:00:00Z")); !errors.Is(err, errStale) {
		t.Fatalf("check after change: %v", err)
	}
	if err := run(args, io.Discard, clock("2026-06-01T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if third, _ := os.ReadFile(out); !strings.Contains(string(third), "2026-06-01T00:00:00Z") {
		t.Fatal("generated_at not updated")
	}

	// Invalid template fails both modes.
	if err := os.WriteFile(filepath.Join(dir, "tiny-chat.yaml"), []byte(tpl+"bogus: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(append(args, "-check"), io.Discard, time.Now); err == nil || errors.Is(err, errStale) {
		t.Fatalf("invalid template: %v", err)
	}
}
