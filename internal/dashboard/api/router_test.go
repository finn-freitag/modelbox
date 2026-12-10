package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/finn-freitag/modelbox/internal/dashboard/config"
)

func TestFallbackAndHeaders(t *testing.T) {
	u, _ := url.Parse("https://mbx.example.com")
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "SPA") })
	a := New(nil, nil, nil, ui, &config.Config{PublicURL: u}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cases := []struct {
		method, path string
		status       int
		body, csp    string
	}{
		{"GET", "/deployments/abc", 200, "SPA", "script-src 'self'"},
		{"GET", "/", 200, "SPA", "frame-ancestors 'none'"},
		{"GET", "/api/v1/nope", 404, `"code":"not_found"`, "default-src 'none'"},
		{"GET", "/v1/nope", 404, `"code":"not_found"`, "default-src 'none'"},
		{"POST", "/somewhere", 405, `"code":"method_not_allowed"`, ""},
		{"GET", "/api/v1/auth/me", 401, `"code":"unauthorized"`, "default-src 'none'"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.body) {
			t.Errorf("%s %s: %d %q", c.method, c.path, rec.Code, rec.Body.String())
		}
		h := rec.Header()
		if h.Get("X-Request-Id") == "" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" ||
			!strings.Contains(h.Get("Strict-Transport-Security"), "max-age") {
			t.Errorf("%s: security headers missing: %v", c.path, h)
		}
		if c.csp != "" && !strings.Contains(h.Get("Content-Security-Policy"), c.csp) {
			t.Errorf("%s: CSP %q", c.path, h.Get("Content-Security-Policy"))
		}
	}
}
