package filestore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// flaky serves data but breaks every connection after chunk bytes.
type flaky struct {
	data     []byte
	chunk    int
	noRange  bool
	requests int
}

func (f *flaky) RoundTrip(r *http.Request) (*http.Response, error) {
	f.requests++
	from, status := 0, http.StatusOK
	h := http.Header{}
	if rg := r.Header.Get("Range"); rg != "" && !f.noRange {
		fmt.Sscanf(rg, "bytes=%d-", &from)
		status = http.StatusPartialContent
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(f.data)-1, len(f.data)))
	}
	rest := f.data[from:]
	var body io.Reader = bytes.NewReader(rest)
	if f.chunk > 0 && len(rest) > f.chunk {
		body = io.MultiReader(bytes.NewReader(rest[:f.chunk]), errReader{})
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(body), ContentLength: int64(len(rest)), Request: r}, nil
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func newStore(t *testing.T, rt http.RoundTripper, maxSize int64) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := New("test", dir, maxSize, rt, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.resumeDelay = time.Millisecond
	return s, dir
}

func file(data []byte, size int64) File {
	h := sha256.Sum256(data)
	return File{Name: "vae/x.gguf", URL: "https://huggingface.co/a/b/x.gguf", SHA256: hex.EncodeToString(h[:]), Size: size}
}

func TestResume(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 1000)
	f := &flaky{data: data, chunk: 3000}
	s, dir := newStore(t, f, 1<<20)
	if err := s.Ensure(context.Background(), file(data, int64(len(data))), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "vae", "x.gguf")); !bytes.Equal(got, data) || f.requests != 4 {
		t.Errorf("%d bytes after %d requests", len(got), f.requests)
	}

	// A server without ranges starts over; it must not be asked forever.
	f = &flaky{data: data, chunk: 3000, noRange: true}
	s, dir = newStore(t, f, 1<<20)
	if err := s.Ensure(context.Background(), file(data, 0), nil); err == nil {
		t.Error("broken download succeeded")
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "vae")); len(left) != 0 || f.requests > maxResumes+2 {
		t.Errorf("left behind %v after %d requests", left, f.requests)
	}
}

func TestPermanentErrors(t *testing.T) {
	data := []byte("model")
	for name, c := range map[string]struct {
		f    File
		max  int64
		want string
	}{
		"other size":    {file(data, 7), 100, "offers 5 bytes, expected 7"},
		"too large":     {file(data, 0), 4, "exceed max_download_size"},
		"known to be":   {file(data, 5), 4, "exceeds max_download_size"},
		"wrong content": {File{Name: "x", URL: "https://huggingface.co/x", SHA256: strings.Repeat("0", 64)}, 100, "sha256 mismatch"},
	} {
		s, _ := newStore(t, &flaky{data: data}, c.max)
		err := s.Ensure(context.Background(), c.f, nil)
		var pe *PermanentError
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNewRemovesUnfinishedDownloads(t *testing.T) {
	_, dir := newStore(t, nil, 1)
	os.MkdirAll(filepath.Join(dir, "vae"), 0o755)
	for _, n := range []string{".x.gguf.part-123", "keep.gguf", ".hidden"} {
		os.WriteFile(filepath.Join(dir, "vae", n), nil, 0o600)
	}
	if _, err := New("test", dir, 1, nil, slog.Default()); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(filepath.Join(dir, "vae"))
	if len(left) != 2 || left[0].Name() != ".hidden" || left[1].Name() != "keep.gguf" {
		t.Errorf("left: %v", left)
	}
}
