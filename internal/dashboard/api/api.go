// Package api is the dashboard HTTP layer: routing, authentication
// (session cookie or API key), CSRF (header + Origin), request ids, body
// limits, security headers and uniform errors. Business rules live in core,
// inference in gateway, MCP in mcpsrv.
//
// Every route is registered through API.handle so that Routes() lists them
// all; a test checks that docs/openapi.yaml documents every route.
package api

import (
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/auth"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/config"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/gateway"
	"github.com/finn-freitag/modelbox/internal/dashboard/httpx"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// SessionCookie is the session cookie name.
const SessionCookie = "mbx_session"

// Route is a registered method + path pattern.
type Route struct{ Method, Path string }

// API serves HTTP.
type API struct {
	Core   *core.Core
	GW     *gateway.Gateway
	MCP    http.Handler
	UI     http.Handler
	Cfg    *config.Config
	Log    *slog.Logger
	logins *auth.LoginLimiter
	mux    *http.ServeMux
	routes []Route
	// BodyTimeout is the default request body read deadline applied to
	// every request before routing (default httpx.ManagementBodyTimeout).
	BodyTimeout time.Duration
	// KeepAlive is the SSE keep-alive and credential re-validation interval
	// of GET /api/v1/events (default 15s).
	KeepAlive time.Duration
}

// New builds the router.
func New(c *core.Core, gw *gateway.Gateway, mcpHandler, ui http.Handler, cfg *config.Config, log *slog.Logger) *API {
	a := &API{Core: c, GW: gw, MCP: mcpHandler, UI: ui, Cfg: cfg, Log: log, logins: auth.NewLoginLimiter(), mux: http.NewServeMux(), KeepAlive: 15 * time.Second}
	a.registerRoutes()
	return a
}

// Routes returns all registered API routes.
func (a *API) Routes() []Route { return append([]Route(nil), a.routes...) }

func (a *API) handle(method, path string, h http.Handler) {
	a.routes = append(a.routes, Route{method, path})
	a.mux.Handle(method+" "+path, h)
}

// ServeHTTP implements http.Handler with the global middleware.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := httpx.NewRequestID()
	ip := auth.ClientIP(r, a.Cfg.TrustedProxies)
	r = r.WithContext(httpx.WithRequestID(r.Context(), id, ip))
	h := w.Header()
	h.Set(httpx.RequestIDHeader, id)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
	if a.Cfg.PublicURL.Scheme == "https" {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	if isAPIPath(r.URL.Path) {
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Cache-Control", "no-store")
	} else {
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; font-src 'self'; "+
			"connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	}
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			a.Log.Error("panic", "request_id", id, "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
			httpx.WriteError(w, r, nil, apierr.New(apierr.Internal, "internal error"))
		}
	}()
	// Default body read deadline for every request with a body, before any
	// routing or authentication (L2): requests rejected early (401/403/404/
	// 405/CSRF, MCP auth failures) are drained by net/http after the handler
	// returns, and a trickling client must not hold the connection. Handlers
	// extend it (e.g. uploads).
	bt := a.BodyTimeout
	if bt <= 0 {
		bt = httpx.ManagementBodyTimeout
	}
	httpx.BodyDeadline(w, r, bt)
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w}
	a.mux.ServeHTTP(sw, r)
	a.Log.Debug("request", "request_id", id, "method", r.Method, "path", r.URL.Path, "status", sw.status, "ip", ip, "took", time.Since(start).Round(time.Millisecond))
}

func isAPIPath(p string) bool {
	return strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/v1/") || p == "/v1" || strings.HasPrefix(p, "/mcp") || p == "/healthz"
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(c int) {
	if s.status == 0 {
		s.status = c
	}
	s.ResponseWriter.WriteHeader(c)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = 200
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// ---------------------------------------------------------------- authentication

type authResult struct {
	p    *authz.Principal
	user *store.User
	key  *store.APIKey
}

// bearer extracts an API key from Authorization or x-api-key.
func bearer(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if k, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(k)
		}
		return "\x00invalid"
	}
	return strings.TrimSpace(r.Header.Get("X-Api-Key"))
}

// authenticate resolves the caller. allowSession controls whether the
// session cookie is accepted (not for /v1).
func (a *API) authenticate(r *http.Request, allowSession bool) (*authResult, error) {
	if k := bearer(r); k != "" {
		p, key, err := a.Core.KeyPrincipal(r.Context(), k)
		if err != nil {
			if errors.Is(err, apierr.ErrNotFound) {
				return nil, apierr.New(apierr.Unauthorized, "invalid or expired API key")
			}
			return nil, err
		}
		if a.GW != nil && a.GW.Usage != nil {
			a.GW.Usage.TouchKey(p) // last_used_at for every authenticated use
		}
		return &authResult{p: p, key: key}, nil
	}
	if allowSession {
		if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
			p, u, err := a.Core.SessionPrincipal(r.Context(), c.Value)
			if err == nil {
				if reason := auth.CheckCSRF(r, a.Cfg.Origin()); reason != "" {
					return nil, apierr.New(apierr.CSRF, "CSRF check failed: %s", reason)
				}
				return &authResult{p: p, user: u}, nil
			}
			if !errors.Is(err, apierr.ErrNotFound) {
				return nil, err
			}
		}
	}
	return nil, apierr.New(apierr.Unauthorized, "authentication required")
}

type mgmtHandler func(w http.ResponseWriter, r *http.Request, ac core.Actor) error

// passwordChangeAllowed lists routes usable while must_change_password.
var passwordChangeAllowed = map[string]bool{"/api/v1/auth/me": true, "/api/v1/auth/logout": true, "/api/v1/auth/change-password": true}

// mgmt wraps a management handler: authentication on the management
// surface, CSRF for sessions, forced password change, native errors.
func (a *API) mgmt(h mgmtHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res, err := a.authenticate(r, true)
		if err == nil && !res.p.AllowSurface(authz.SurfaceManagement) {
			err = apierr.New(apierr.Forbidden, "this API key lacks the manage scope (or its owner's role is too low)")
		}
		if err == nil && res.user != nil && res.user.MustChangePassword && !passwordChangeAllowed[r.URL.Path] {
			err = apierr.New(apierr.Forbidden, "you must change your password first").WithDetails(map[string]any{"must_change_password": true})
		}
		if err == nil {
			httpx.BodyDeadline(w, r, httpx.ManagementBodyTimeout)
			r.Body = http.MaxBytesReader(w, r.Body, a.Cfg.MaxBodyBytes)
			err = h(w, r, core.Actor{P: res.p, IP: httpx.ClientIP(r.Context())})
		}
		if err != nil {
			httpx.WriteError(w, r, a.Log, err)
		}
	})
}

type inferHandler func(w http.ResponseWriter, r *http.Request, p *authz.Principal, keyLimit *int)

// native wraps native inference routes (API key or session).
func (a *API) native(h inferHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res, err := a.authenticate(r, true)
		if err == nil && res.user != nil && res.user.MustChangePassword {
			err = apierr.New(apierr.Forbidden, "you must change your password first")
		}
		if err != nil {
			httpx.WriteError(w, r, a.Log, err)
			return
		}
		var limit *int
		if res.key != nil {
			limit = res.key.RateLimitPerMinute
		}
		release, err := a.admit(r, res.p)
		if err != nil {
			httpx.DrainBody(r, a.Cfg.MaxInferenceBodyBytes)
			httpx.WriteError(w, r, a.Log, err)
			return
		}
		ctx, finish := gateway.WithSlot(gateway.WithCaller(r.Context(), res.p), release)
		defer finish()
		r = r.WithContext(ctx)
		inferenceBodyDeadline(w, r)
		h(w, r, res.p, limit)
	})
}

// openai wraps /v1 routes (API key only, OpenAI error envelope).
func (a *API) openai(h inferHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res, err := a.authenticate(r, false)
		if err == nil && !res.p.AllowSurface(authz.SurfaceInference) {
			err = apierr.New(apierr.Forbidden, "this API key lacks the inference scope")
		}
		if err != nil {
			httpx.WriteOpenAIError(w, r, a.Log, err)
			return
		}
		release, err := a.admit(r, res.p)
		if err != nil {
			httpx.DrainBody(r, a.Cfg.MaxInferenceBodyBytes)
			httpx.WriteOpenAIError(w, r, a.Log, err)
			return
		}
		defer release()
		r = r.WithContext(gateway.WithCaller(r.Context(), res.p))
		inferenceBodyDeadline(w, r)
		h(w, r, res.p, res.key.RateLimitPerMinute)
	})
}

// admit takes a concurrency slot for inference calls (POST); model listings
// are not limited.
func (a *API) admit(r *http.Request, p *authz.Principal) (func(), error) {
	if r.Method != http.MethodPost || a.GW == nil {
		return func() {}, nil
	}
	return a.GW.Acquire(p)
}

// inferenceBodyDeadline bounds reading inference bodies (longer for
// multipart uploads).
func inferenceBodyDeadline(w http.ResponseWriter, r *http.Request) {
	d := httpx.InferenceBodyTimeout
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/") {
		d = httpx.UploadBodyTimeout
	}
	httpx.BodyDeadline(w, r, d)
}

func (a *API) setSessionCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: a.Cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}
