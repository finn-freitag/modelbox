package api

import (
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/config"
)

// L2 (regression for the auditor's slowpoc): a request rejected before any
// handler reads its body (here: unknown API path → 404, the same path a 401 or
// CSRF rejection takes) must not let a client trickling the body hold the
// connection: the global body deadline cuts it off.
func TestSlowBodyOnEarlyRejection(t *testing.T) {
	u, _ := url.Parse("http://localhost")
	a := New(nil, nil, nil, nil, &config.Config{PublicURL: u}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.BodyTimeout = 500 * time.Millisecond
	srv := httptest.NewUnstartedServer(a)
	srv.Config.ReadHeaderTimeout = 2 * time.Second
	srv.Config.IdleTimeout = 120 * time.Second
	srv.Start()
	defer srv.Close()

	for _, mode := range []string{"content-length", "chunked"} {
		c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		hdr := "POST /api/v1/nope HTTP/1.1\r\nHost: x\r\nContent-Length: 200000\r\n\r\n"
		if mode == "chunked" {
			hdr = "POST /api/v1/nope HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n"
		}
		_, _ = c.Write([]byte(hdr))
		buf := make([]byte, 4096)
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if n, _ := c.Read(buf); !strings.Contains(string(buf[:n]), "404") {
			t.Fatalf("%s: unexpected response %q", mode, buf[:n])
		}
		start := time.Now()
		closed := false
		for time.Since(start) < 6*time.Second {
			chunk := "a"
			if mode == "chunked" {
				chunk = "1\r\na\r\n"
			}
			if _, err := c.Write([]byte(chunk)); err != nil {
				closed = true
				break
			}
			// A closed connection shows up as EOF/reset on read.
			_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			if _, err := c.Read(buf); err != nil {
				if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
					closed = true
					break
				}
			}
		}
		c.Close()
		if !closed {
			t.Fatalf("%s: trickling client still connected after %s", mode, time.Since(start).Round(time.Second))
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("%s: cut off only after %s", mode, d)
		}
	}
}
