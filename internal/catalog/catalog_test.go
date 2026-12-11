package catalog

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const ollamaYAML = `id: gemma4-e4b
name: Gemma 4 E4B
vendor: Google
description: Small multimodal model.
license: Apache-2.0
license_url: https://ai.google.dev/gemma/apache_2
capabilities: [chat, vision]
driver: ollama
model_ref: { name: "gemma4:e4b", digest: "sha256:9077fe9d2ae1a4a41a868836b56b8163731a8fe16621397028c2c76f838c6907" }
requirements: { ram: 6G, disk: 7G, vram: 0, prefers_gpu: true }
defaults: { num_ctx: 8192, temperature: 0.7, keep_alive: 30m }
limits:   { num_ctx: { max: 32768 } }
tags: [office, multilingual]
`

const whisperYAML = `id: whisper-tiny-en
name: Whisper tiny.en
license: MIT
capabilities: [stt]
driver: whispercpp
model_ref:
  url: https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-tiny.en-q5_1.bin
  sha256: c77c5766f1cef09b6b7d47f21b546cbddd4157886b3b5d6d4f709e91e66c7c2b
  filename: ggml-tiny.en-q5_1.bin
requirements: { ram: 512M, disk: 32M }
defaults: { language: en }
`

func TestParseTemplate(t *testing.T) {
	tpl, err := ParseTemplate([]byte(ollamaYAML))
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Requirements.RAM != 6<<30 || tpl.Requirements.Disk != 7<<30 || !tpl.Requirements.PrefersGPU {
		t.Errorf("requirements = %+v", tpl.Requirements)
	}
	if tpl.Defaults["num_ctx"] != int64(8192) || tpl.Defaults["temperature"] != 0.7 {
		t.Errorf("defaults not canonical: %#v", tpl.Defaults)
	}
	if got := tpl.EffectiveMCPTools(); !reflect.DeepEqual(got, []string{ToolChat}) {
		t.Errorf("mcp tools = %v", got)
	}
	w, err := ParseTemplate([]byte(whisperYAML))
	if err != nil {
		t.Fatal(err)
	}
	if !w.ModelRef.IsFile() || !reflect.DeepEqual(w.EffectiveMCPTools(), []string{ToolTranscribe}) {
		t.Errorf("whisper template = %+v", w)
	}
}

func TestParseTemplateRejects(t *testing.T) {
	tests := []struct {
		name, yaml, want string
	}{
		{"unknown field", ollamaYAML + "foo: bar\n", "field foo not found"},
		{"two documents", ollamaYAML + "---\nid: x\n", "exactly one"},
		{"empty", "", "empty"},
		{"bad id", strings.Replace(ollamaYAML, "id: gemma4-e4b", "id: Gemma_4", 1), "id"},
		{"one-char id", strings.Replace(ollamaYAML, "id: gemma4-e4b", "id: g", 1), "id"},
		{"bad capability", strings.Replace(ollamaYAML, "[chat, vision]", "[chat, telepathy]", 1), "unknown capability"},
		{"stt on ollama", strings.Replace(ollamaYAML, "[chat, vision]", "[stt]", 1), "not supported by driver"},
		{"dup capability", strings.Replace(ollamaYAML, "[chat, vision]", "[chat, chat]", 1), "duplicate capability"},
		{"bad driver", strings.Replace(ollamaYAML, "driver: ollama", "driver: vllm", 1), "driver"},
		{"bad size", strings.Replace(ollamaYAML, "ram: 6G", "ram: 6X", 1), "invalid size"},
		{"zero ram", strings.Replace(ollamaYAML, "ram: 6G", "ram: 0", 1), "requirements.ram"},
		{"bad ollama name", strings.Replace(ollamaYAML, `"gemma4:e4b"`, `"evil.com/x/y:z"`, 1), "invalid ollama model name"},
		{"bad digest", strings.Replace(ollamaYAML, "sha256:9077", "md5:9077", 1), "digest"},
		{"unknown default", strings.Replace(ollamaYAML, "num_ctx: 8192,", "max_tokens: 5,", 1), "unknown option"},
		{"default above limit", strings.Replace(ollamaYAML, "num_ctx: 8192,", "num_ctx: 65536,", 1), "exceeds the maximum"},
		{"adjustable in template (M4)", strings.Replace(ollamaYAML, "num_ctx: { max: 32768 }", "num_ctx: { max: 32768, adjustable: true }", 1), "only be set on a deployment"},
		{"bad limit", strings.Replace(ollamaYAML, "num_ctx: { max: 32768 }", "keep: { max: 1 }", 1), "limits"},
		{"http license url", strings.Replace(ollamaYAML, "https://ai.google.dev", "http://ai.google.dev", 1), "license_url"},
		{"bad tag", strings.Replace(ollamaYAML, "[office, multilingual]", "[Office]", 1), "tag"},
		{"mcp tool without capability", ollamaYAML + "mcp_tools: [transcribe]\n", "requires a matching capability"},
		{"missing license", strings.Replace(ollamaYAML, "license: Apache-2.0\n", "", 1), "license is required"},
		{"whisper http url", strings.Replace(whisperYAML, "url: https://", "url: http://", 1), "https"},
		{"whisper other host", strings.Replace(whisperYAML, "huggingface.co/", "example.com/", 1), "not allowed"},
		{"whisper subdomain host", strings.Replace(whisperYAML, "huggingface.co/", "cdn.huggingface.co/", 1), "not allowed"},
		{"whisper port", strings.Replace(whisperYAML, "huggingface.co/", "huggingface.co:8443/", 1), "port"},
		{"whisper userinfo", strings.Replace(whisperYAML, "https://huggingface.co/", "https://a:b@huggingface.co/", 1), "credentials"},
		{"whisper missing sha", strings.Replace(whisperYAML, "  sha256: c77c5766f1cef09b6b7d47f21b546cbddd4157886b3b5d6d4f709e91e66c7c2b\n", "", 1), "sha256"},
		{"whisper traversal filename", strings.Replace(whisperYAML, "filename: ggml-tiny.en-q5_1.bin", "filename: ../../etc/x.bin", 1), "file name"},
		{"whisper dotdot filename", strings.Replace(whisperYAML, "filename: ggml-tiny.en-q5_1.bin", "filename: a..b.bin", 1), "file name"},
		{"whisper wrong ext", strings.Replace(whisperYAML, "filename: ggml-tiny.en-q5_1.bin", "filename: run.sh", 1), "must end"},
		{"whisper system prompt", whisperYAML + "system_prompt: hi\n", "system_prompt"},
		{"whisper ollama option", strings.Replace(whisperYAML, "language: en", "num_ctx: 2048", 1), "unknown option"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseTemplate([]byte(tt.yaml))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestValidationErrorAggregates(t *testing.T) {
	tpl := Template{ID: "x"}
	err := tpl.Validate()
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Problems) < 5 {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateOllamaName(t *testing.T) {
	good := []string{"gemma4:e4b", "qwen3.5:0.8b", "all-minilm:22m", "nomic-embed-text", "library/qwen3:4b",
		"user/my-model:latest", "hf.co/unsloth/Qwen3-4B-GGUF:Q4_K_M", "hf.co/bartowski/gemma-3-1b-it-GGUF"}
	bad := []string{"", "Gemma4:e4b", "hf.co/onlyuser", "a/b/c", "registry.example.com/x/y", "x:", ":tag",
		"hf.co/../x", "model:tag:tag", "model name", "hf.co/user/repo/extra"}
	for _, n := range good {
		if err := ValidateOllamaName(n); err != nil {
			t.Errorf("%q rejected: %v", n, err)
		}
	}
	for _, n := range bad {
		if err := ValidateOllamaName(n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

func TestParseSize(t *testing.T) {
	good := map[string]Size{
		"0": 0, "1048576": 1 << 20, "512M": 512 << 20, "6G": 6 << 30, "6g": 6 << 30, "6GB": 6 << 30,
		"6GiB": 6 << 30, "1.5G": 3 << 29, "100K": 100 << 10, "2T": 2 << 40, " 7G ": 7 << 30,
	}
	for in, want := range good {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "G", "-1G", "abc", "6X", "1.5", "1e3G", "99999999999T"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) succeeded", in)
		}
	}
	for s, want := range map[Size]string{6 << 30: "6G", 512 << 20: "512M", 1000: "1000", 0: "0", 1536 << 20: "1536M"} {
		if s.String() != want {
			t.Errorf("Size(%d).String() = %q, want %q", s, s.String(), want)
		}
	}
	var s Size
	if err := s.UnmarshalJSON([]byte(`"2G"`)); err != nil || s != 2<<30 {
		t.Errorf("UnmarshalJSON string: %d %v", s, err)
	}
	if err := s.UnmarshalJSON([]byte(`123`)); err != nil || s != 123 {
		t.Errorf("UnmarshalJSON number: %d %v", s, err)
	}
	if b, _ := Size(5).MarshalJSON(); string(b) != "5" {
		t.Errorf("MarshalJSON = %s", b)
	}
}

func TestCatalogRoundTripAndMerge(t *testing.T) {
	a, _ := ParseTemplate([]byte(ollamaYAML))
	w, _ := ParseTemplate([]byte(whisperYAML))
	ts := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c, err := New([]Template{w, a}, ts)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.IDs(), []string{"gemma4-e4b", "whisper-tiny-en"}) {
		t.Fatalf("ids = %v", c.IDs())
	}
	data, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"ram_bytes": 6442450944`) {
		t.Errorf("sizes not emitted as bytes:\n%s", data)
	}
	c2, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !c.SameContent(c2) || !c2.GeneratedAt.Equal(ts) {
		t.Fatal("round trip changed content")
	}
	data2, _ := c2.Marshal()
	if string(data) != string(data2) {
		t.Fatal("marshal not deterministic")
	}
	got, ok := c2.Get("gemma4-e4b")
	if !ok || got.Defaults["num_ctx"] != int64(8192) {
		t.Fatalf("Get = %+v %v", got, ok)
	}
	got.Defaults["num_ctx"] = int64(1)
	if again, _ := c2.Get("gemma4-e4b"); again.Defaults["num_ctx"] != int64(8192) {
		t.Fatal("Get returned shared map")
	}
	if _, ok := c2.Get("nope"); ok {
		t.Fatal("Get found missing id")
	}

	if _, err := New([]Template{a, a}, ts); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate ids: %v", err)
	}

	override := a.Clone()
	override.Name = "Gemma override"
	later := ts.Add(time.Hour)
	c3, err := New([]Template{override}, later)
	if err != nil {
		t.Fatal(err)
	}
	m := Merge(c, nil, c3)
	if g, _ := m.Get("gemma4-e4b"); g.Name != "Gemma override" {
		t.Errorf("later source did not override: %q", g.Name)
	}
	if len(m.Templates) != 2 || !m.GeneratedAt.Equal(later) {
		t.Errorf("merge = %+v", m)
	}
}

func TestParseRejects(t *testing.T) {
	for name, doc := range map[string]string{
		"schema":                 `{"schema":2,"generated_at":"2026-12-10T00:00:00Z","templates":[]}`,
		"unknown":                `{"schema":1,"generated_at":"2026-12-10T00:00:00Z","templates":[],"x":1}`,
		"trailing":               `{"schema":1,"generated_at":"2026-12-10T00:00:00Z","templates":[]} {}`,
		"invalid":                `{"schema":1,"generated_at":"2026-12-10T00:00:00Z","templates":[{"id":"x"}]}`,
		"unknown template field": `{"schema":1,"generated_at":"2026-12-10T00:00:00Z","templates":[{"id":"abc","evil":1}]}`,
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if c, err := Parse([]byte(`{"schema":1,"generated_at":"2026-12-10T00:00:00Z","templates":[]}`)); err != nil || len(c.Templates) != 0 {
		t.Errorf("empty catalog: %v", err)
	}
}

func TestLoadDir(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("gemma4-e4b.yaml", ollamaYAML)
	write("whisper-tiny-en.yml", whisperYAML)
	write("README.md", "ignored")
	ts, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].ID != "gemma4-e4b" {
		t.Fatalf("got %d templates", len(ts))
	}
	write("wrong-name.yaml", ollamaYAML)
	if _, err := LoadDir(dir); err == nil || !strings.Contains(err.Error(), "must equal file name") {
		t.Fatalf("err = %v", err)
	}
}
