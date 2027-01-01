package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/auth"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/httpx"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/dashboard/version"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	"github.com/finn-freitag/modelbox/internal/pki"
)

func (a *API) registerRoutes() {
	a.handle("GET", "/healthz", http.HandlerFunc(a.healthz))
	a.handle("GET", "/api/v1/info", http.HandlerFunc(a.info))

	a.handle("POST", "/api/v1/auth/login", http.HandlerFunc(a.login))
	a.handle("POST", "/api/v1/auth/logout", a.mgmt(a.logout))
	a.handle("GET", "/api/v1/auth/me", a.mgmt(a.me))
	a.handle("POST", "/api/v1/auth/change-password", a.mgmt(a.changePassword))

	a.handle("GET", "/api/v1/users", a.mgmt(a.listUsers))
	a.handle("POST", "/api/v1/users", a.mgmt(a.createUser))
	a.handle("GET", "/api/v1/users/{id}", a.mgmt(a.getUser))
	a.handle("PATCH", "/api/v1/users/{id}", a.mgmt(a.updateUser))
	a.handle("DELETE", "/api/v1/users/{id}", a.mgmt(a.deleteUser))

	a.handle("GET", "/api/v1/api-keys", a.mgmt(a.listKeys))
	a.handle("POST", "/api/v1/api-keys", a.mgmt(a.createKey))
	a.handle("PATCH", "/api/v1/api-keys/{id}", a.mgmt(a.updateKey))
	a.handle("POST", "/api/v1/api-keys/{id}/rotate", a.mgmt(a.rotateKey))
	a.handle("DELETE", "/api/v1/api-keys/{id}", a.mgmt(a.deleteKey))

	a.handle("GET", "/api/v1/catalog", a.mgmt(a.catalog))
	a.handle("POST", "/api/v1/catalog/reload", a.mgmt(a.reloadCatalog))
	a.handle("GET", "/api/v1/catalog/{id}", a.mgmt(a.template))
	a.handle("GET", "/api/v1/catalog/drivers/{driver}/schema", a.mgmt(a.driverSchema))

	a.handle("GET", "/api/v1/deployments", a.mgmt(a.listDeployments))
	a.handle("POST", "/api/v1/deployments", a.mgmt(a.createDeployment))
	a.handle("POST", "/api/v1/deployments/plan", a.mgmt(a.planDeployment))
	a.handle("GET", "/api/v1/deployments/{id}", a.mgmt(a.getDeployment))
	a.handle("PATCH", "/api/v1/deployments/{id}", a.mgmt(a.updateDeployment))
	a.handle("DELETE", "/api/v1/deployments/{id}", a.mgmt(a.deleteDeployment))

	a.handle("GET", "/api/v1/nodes", a.mgmt(a.listNodes))
	a.handle("GET", "/api/v1/nodes/{id}", a.mgmt(a.getNode))
	a.handle("PATCH", "/api/v1/nodes/{id}", a.mgmt(a.updateNode))
	a.handle("DELETE", "/api/v1/nodes/{id}", a.mgmt(a.deleteNode))
	a.handle("POST", "/api/v1/nodes/{id}/revoke", a.mgmt(a.revokeNode))

	a.handle("GET", "/api/v1/enroll-tokens", a.mgmt(a.listTokens))
	a.handle("POST", "/api/v1/enroll-tokens", a.mgmt(a.createToken))
	a.handle("DELETE", "/api/v1/enroll-tokens/{id}", a.mgmt(a.deleteToken))

	a.handle("GET", "/api/v1/settings", a.mgmt(a.getSettings))
	a.handle("PUT", "/api/v1/settings", a.mgmt(a.putSettings))
	a.handle("GET", "/api/v1/audit", a.mgmt(a.audit))
	a.handle("GET", "/api/v1/usage", a.mgmt(a.usage))
	a.handle("GET", "/api/v1/events", a.mgmt(a.events))

	gw := a.GW
	a.handle("GET", "/api/v1/models", a.native(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, _ *int) { gw.NativeModels(w, r, p) }))
	a.handle("GET", "/api/v1/models/{slug}", a.native(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, _ *int) { gw.NativeModel(w, r, p) }))
	a.handle("GET", "/api/v1/models/{slug}/schema", a.native(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, _ *int) { gw.NativeSchema(w, r, p) }))
	a.handle("POST", "/api/v1/models/{slug}/chat", a.native(gw.NativeChat))
	a.handle("POST", "/api/v1/models/{slug}/generate", a.native(gw.NativeGenerate))
	a.handle("POST", "/api/v1/models/{slug}/embed", a.native(gw.NativeEmbed))
	a.handle("POST", "/api/v1/models/{slug}/ocr", a.native(gw.NativeOCR))
	a.handle("POST", "/api/v1/models/{slug}/transcribe", a.native(gw.NativeTranscribe))
	a.handle("POST", "/api/v1/models/{slug}/images/generate", a.native(gw.NativeImageGenerate))
	a.handle("POST", "/api/v1/models/{slug}/images/edit", a.native(gw.NativeImageEdit))
	a.handle("POST", "/api/v1/models/{slug}/images/upscale", a.native(gw.NativeImageTool(imageapi.OpUpscale)))
	a.handle("POST", "/api/v1/models/{slug}/images/cutout", a.native(gw.NativeImageTool(imageapi.OpCutout)))
	a.handle("POST", "/api/v1/models/{slug}/images/layers", a.native(gw.NativeImageTool(imageapi.OpLayers)))
	a.handle("GET", "/api/v1/jobs/{id}", a.native(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, _ *int) { gw.GetJob(w, r, p) }))
	a.handle("DELETE", "/api/v1/jobs/{id}", a.native(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, _ *int) { gw.DeleteJob(w, r, p) }))

	a.handle("GET", "/v1/models", a.openai(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, _ *int) { gw.OpenAIModels(w, r, p) }))
	a.handle("GET", "/v1/models/{model}", a.openai(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, _ *int) { gw.OpenAIModel(w, r, p) }))
	a.handle("POST", "/v1/chat/completions", a.openai(gw.OpenAIChat))
	a.handle("POST", "/v1/completions", a.openai(gw.OpenAICompletions))
	a.handle("POST", "/v1/embeddings", a.openai(gw.OpenAIEmbeddings))
	a.handle("POST", "/v1/images/generations", a.openai(gw.OpenAIImageGenerations))
	a.handle("POST", "/v1/images/edits", a.openai(gw.OpenAIImageEdits))
	a.handle("POST", "/v1/audio/transcriptions", a.openai(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, l *int) {
		gw.OpenAITranscriptions(w, r, p, l, false)
	}))
	a.handle("POST", "/v1/audio/translations", a.openai(func(w http.ResponseWriter, r *http.Request, p *authz.Principal, l *int) {
		gw.OpenAITranscriptions(w, r, p, l, true)
	}))

	if a.MCP != nil {
		mcpH := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpx.BodyDeadline(w, r, httpx.InferenceBodyTimeout)
			a.MCP.ServeHTTP(w, r)
		})
		for _, m := range []string{"POST", "GET", "DELETE"} {
			a.handle(m, "/mcp", mcpH)
			a.handle(m, "/mcp/{slug}", mcpH)
		}
	}

	// Fallback: unknown API paths get JSON 404s, everything else is the SPA.
	ui := a.UI
	a.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) || ui == nil {
			httpx.WriteError(w, r, nil, apierr.New(apierr.NotFound, "no such endpoint"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.WriteError(w, r, nil, apierr.New(apierr.MethodNotAllowed, "method not allowed"))
			return
		}
		ui.ServeHTTP(w, r)
	}))
}

// ---------------------------------------------------------------- system

func (a *API) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := a.Core.Store.Ping(ctx); err != nil {
		httpx.WriteError(w, r, nil, apierr.New(apierr.Unavailable, "database unavailable"))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) info(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"name": "modelbox", "version": version.Version, "public_url": a.Cfg.PublicURL.String()})
}

// ---------------------------------------------------------------- auth

type meView struct {
	User        *store.User        `json:"user"`
	Permissions []authz.Permission `json:"permissions"`
	Settings    store.Settings     `json:"settings"`
	Auth        string             `json:"auth"`
	APIKey      *store.APIKey      `json:"api_key,omitempty"`
	MustChange  bool               `json:"must_change_password"`
}

func (a *API) meFor(u *store.User, p *authz.Principal, key *store.APIKey) meView {
	v := meView{User: u, Permissions: []authz.Permission{}, Settings: a.Core.Settings(), Auth: "session", MustChange: u.MustChangePassword}
	for _, perm := range authz.PermissionsOf(p.Role) {
		if p.Can(perm) {
			v.Permissions = append(v.Permissions, perm)
		}
	}
	if key != nil {
		v.Auth, v.APIKey = "api_key", key
	}
	return v
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	if reason := auth.CheckCSRF(r, a.Cfg.Origin()); reason != "" {
		httpx.WriteError(w, r, a.Log, apierr.New(apierr.CSRF, "CSRF check failed: %s", reason))
		return
	}
	httpx.BodyDeadline(w, r, httpx.ManagementBodyTimeout)
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(w, r, 16<<10, &req, true); err != nil {
		httpx.WriteError(w, r, a.Log, err)
		return
	}
	if req.Email == "" || req.Password == "" || len(req.Email) > 254 || len(req.Password) > auth.MaxPasswordLen {
		httpx.WriteError(w, r, a.Log, apierr.New(apierr.Validation, "email and password are required"))
		return
	}
	ip := httpx.ClientIP(r.Context())
	if ok, wait := a.logins.Check(ip, req.Email); !ok {
		e := apierr.New(apierr.RateLimited, "too many failed logins, try again later")
		e.RetryAfter = int(wait/time.Second) + 1
		httpx.WriteError(w, r, a.Log, e)
		return
	}
	u, token, err := a.Core.Login(r.Context(), req.Email, req.Password, ip, r.UserAgent())
	if err != nil {
		if e, ok := apierr.As(err); ok && e.Code == apierr.Unauthorized {
			a.logins.Fail(ip, req.Email)
		}
		httpx.WriteError(w, r, a.Log, err)
		return
	}
	a.logins.Succeed(req.Email)
	a.setSessionCookie(w, token, int(a.Cfg.SessionAbsolute/time.Second))
	httpx.WriteJSON(w, http.StatusOK, a.meFor(u, core.Principal(u, nil, ""), nil))
}

func (a *API) logout(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	if err := a.Core.Logout(r.Context(), ac); err != nil {
		return err
	}
	a.setSessionCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) me(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	u, err := a.Core.Store.Q().GetUser(r.Context(), ac.P.UserID)
	if err != nil {
		return err
	}
	var key *store.APIKey
	if ac.P.Key != nil {
		key, _ = a.Core.Store.Q().GetAPIKey(r.Context(), ac.P.Key.ID)
	}
	httpx.WriteJSON(w, http.StatusOK, a.meFor(u, ac.P, key))
	return nil
}

func (a *API) changePassword(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	var req struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if err := httpx.DecodeJSON(w, r, 16<<10, &req, true); err != nil {
		return err
	}
	ip := ac.IP
	if ok, wait := a.logins.Check(ip, ac.P.Email); !ok {
		e := apierr.New(apierr.RateLimited, "too many failed attempts, try again later")
		e.RetryAfter = int(wait/time.Second) + 1
		return e
	}
	if err := a.Core.ChangePassword(r.Context(), ac, req.Current, req.New); err != nil {
		if e, ok := apierr.As(err); ok && e.Code == apierr.Validation && strings.Contains(e.Message, "current password") {
			a.logins.Fail(ip, ac.P.Email)
		}
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- users

type userBrief struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

func (a *API) listUsers(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	us, err := a.Core.ListUsers(r.Context(), ac)
	if err != nil {
		return err
	}
	if !ac.P.Can(authz.PermUsersManage) {
		brief := []userBrief{}
		for _, u := range us {
			if !u.Disabled {
				brief = append(brief, userBrief{u.ID, u.Email, u.Name})
			}
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": brief})
		return nil
	}
	if us == nil {
		us = []*store.User{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": us})
	return nil
}

func validID(id string) error {
	if !store.ValidID(id) {
		return apierr.New(apierr.NotFound, "not found")
	}
	return nil
}

func (a *API) getUser(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	u, err := a.Core.GetUser(r.Context(), ac, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, u)
	return nil
}

func (a *API) createUser(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	var in core.UserInput
	var req struct {
		Email    *string `json:"email"`
		Name     *string `json:"name"`
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
		Password *string `json:"password"`
	}
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &req, true); err != nil {
		return err
	}
	in = core.UserInput{Email: req.Email, Name: req.Name, Role: req.Role, Disabled: req.Disabled, Password: req.Password}
	u, err := a.Core.CreateUser(r.Context(), ac, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, u)
	return nil
}

func (a *API) updateUser(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var req struct {
		Name     *string `json:"name"`
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
		Password *string `json:"password"`
	}
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &req, true); err != nil {
		return err
	}
	u, err := a.Core.UpdateUser(r.Context(), ac, id, core.UserInput{Name: req.Name, Role: req.Role, Disabled: req.Disabled, Password: req.Password})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, u)
	return nil
}

func (a *API) deleteUser(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if err := a.Core.DeleteUser(r.Context(), ac, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- api keys

func (a *API) listKeys(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	ks, err := a.Core.ListAPIKeys(r.Context(), ac, r.URL.Query().Get("all") == "true")
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"api_keys": ks})
	return nil
}

func (a *API) createKey(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	var req struct {
		Name               string         `json:"name"`
		Scopes             []string       `json:"scopes"`
		AllModels          bool           `json:"all_models"`
		DeploymentIDs      []string       `json:"deployment_ids"`
		ExpiresAt          *time.Time     `json:"expires_at"`
		RateLimitPerMinute *int           `json:"rate_limit_per_minute"`
		ModelRateLimits    map[string]int `json:"model_rate_limits"`
	}
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &req, true); err != nil {
		return err
	}
	k, secret, err := a.Core.CreateAPIKey(r.Context(), ac, core.APIKeyInput{Name: req.Name, Scopes: req.Scopes, AllModels: req.AllModels,
		DeploymentIDs: req.DeploymentIDs, ExpiresAt: req.ExpiresAt, RateLimitPerMinute: req.RateLimitPerMinute, ModelRateLimits: req.ModelRateLimits})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"api_key": k, "secret": secret})
	return nil
}

func (a *API) updateKey(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	// expires_at and rate_limit_per_minute: absent = unchanged, null = clear.
	var req struct {
		Name               *string         `json:"name"`
		Scopes             []string        `json:"scopes"`
		AllModels          *bool           `json:"all_models"`
		DeploymentIDs      []string        `json:"deployment_ids"`
		ExpiresAt          json.RawMessage `json:"expires_at"`
		RateLimitPerMinute json.RawMessage `json:"rate_limit_per_minute"`
		ModelRateLimits    map[string]int  `json:"model_rate_limits"`
	}
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &req, true); err != nil {
		return err
	}
	in := core.APIKeyUpdate{Name: req.Name, Scopes: req.Scopes, AllModels: req.AllModels, DeploymentIDs: req.DeploymentIDs,
		ModelRateLimits: req.ModelRateLimits}
	if req.Scopes != nil && len(req.Scopes) == 0 {
		return apierr.New(apierr.Validation, "at least one scope is required")
	}
	switch {
	case len(req.ExpiresAt) == 0:
	case string(req.ExpiresAt) == "null":
		in.ClearExpiry = true
	default:
		var t time.Time
		if err := json.Unmarshal(req.ExpiresAt, &t); err != nil {
			return apierr.New(apierr.Validation, "expires_at must be an RFC 3339 time or null")
		}
		in.ExpiresAt = &t
	}
	switch {
	case len(req.RateLimitPerMinute) == 0:
	case string(req.RateLimitPerMinute) == "null":
		in.ClearRateLimit = true
	default:
		var n int
		if err := json.Unmarshal(req.RateLimitPerMinute, &n); err != nil {
			return apierr.New(apierr.Validation, "rate_limit_per_minute must be an integer or null")
		}
		in.RateLimitPerMinute = &n
	}
	k, err := a.Core.UpdateAPIKey(r.Context(), ac, id, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"api_key": k})
	return nil
}

func (a *API) rotateKey(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	k, secret, err := a.Core.RotateAPIKey(r.Context(), ac, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"api_key": k, "secret": secret})
	return nil
}

func (a *API) deleteKey(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if err := a.Core.DeleteAPIKey(r.Context(), ac, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- catalog

func (a *API) catalogResponse(r *http.Request, ac core.Actor) (map[string]any, error) {
	entries, err := a.Core.CatalogView(r.Context(), ac)
	if err != nil {
		return nil, err
	}
	return map[string]any{"generated_at": a.Core.Catalog.Catalog().GeneratedAt, "templates": entries, "sources": a.Core.Catalog.Sources()}, nil
}

func (a *API) catalog(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	resp, err := a.catalogResponse(r, ac)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
	return nil
}

func (a *API) reloadCatalog(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	if !ac.P.Can(authz.PermCatalogReload) {
		return apierr.New(apierr.Forbidden, "insufficient permissions")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	a.Core.Catalog.Reload(ctx)
	a.Core.Audit(r.Context(), ac, "catalog.reload", "catalog", "", nil)
	a.Core.PublishCatalog()
	return a.catalog(w, r, ac)
}

func (a *API) template(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	if !ac.P.Can(authz.PermCatalogRead) {
		return apierr.New(apierr.Forbidden, "insufficient permissions")
	}
	t, ok := a.Core.Catalog.Get(r.PathValue("id"))
	if !ok {
		return apierr.New(apierr.NotFound, "template not found")
	}
	sch, err := options.JSONSchema(t.Driver, t.Defaults, t.Limits)
	if err != nil {
		return err
	}
	catalog.TrimSchema(t.Driver, t.Capabilities, sch)
	b, _ := json.Marshal(t)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	out["options_schema"] = sch
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *API) driverSchema(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	if !ac.P.Can(authz.PermCatalogRead) {
		return apierr.New(apierr.Forbidden, "insufficient permissions")
	}
	d := r.PathValue("driver")
	if !options.KnownDriver(d) {
		return apierr.New(apierr.NotFound, "unknown driver")
	}
	sch, err := options.JSONSchema(d, nil, nil)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, sch)
	return nil
}

// ---------------------------------------------------------------- deployments

func (a *API) listDeployments(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	ds, err := a.Core.ListDeployments(r.Context(), ac)
	if err != nil {
		return err
	}
	out := make([]core.DeploymentView, 0, len(ds))
	for _, d := range ds {
		out = append(out, a.Core.DeploymentView(d, ac.P))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deployments": out})
	return nil
}

func (a *API) decodeDeploymentInput(w http.ResponseWriter, r *http.Request) (core.DeploymentInput, error) {
	var in core.DeploymentInput
	err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &in, true)
	return in, err
}

func (a *API) createDeployment(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	in, err := a.decodeDeploymentInput(w, r)
	if err != nil {
		return err
	}
	d, err := a.Core.CreateDeployment(r.Context(), ac, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, a.Core.DeploymentView(d, ac.P))
	return nil
}

func (a *API) planDeployment(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	var in core.PlanInput
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &in, true); err != nil {
		return err
	}
	sel, cands, err := a.Core.PlanDeployment(r.Context(), ac, in)
	if err != nil {
		return err
	}
	var s *string
	if sel != "" {
		s = &sel
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"selected_node_id": s, "candidates": cands})
	return nil
}

func (a *API) getDeployment(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	d, err := a.Core.GetDeployment(r.Context(), ac, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, a.Core.DeploymentView(d, ac.P))
	return nil
}

func (a *API) updateDeployment(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var in core.DeploymentUpdate
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &in, true); err != nil {
		return err
	}
	d, err := a.Core.UpdateDeployment(r.Context(), ac, id, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, a.Core.DeploymentView(d, ac.P))
	return nil
}

func (a *API) deleteDeployment(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	d, gone, err := a.Core.DeleteDeployment(r.Context(), ac, id, r.URL.Query().Get("force") == "true")
	if err != nil {
		return err
	}
	if gone {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	httpx.WriteJSON(w, http.StatusAccepted, a.Core.DeploymentView(d, ac.P))
	return nil
}

// ---------------------------------------------------------------- nodes

func (a *API) nodeView(ctx context.Context, n *store.Node) core.NodeView {
	deps, _ := a.Core.Store.Q().ListNodeDeployments(ctx, n.ID)
	return a.Core.NodeView(n, deps)
}

func (a *API) listNodes(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	ns, err := a.Core.ListNodes(r.Context(), ac)
	if err != nil {
		return err
	}
	all, err := a.Core.Store.Q().ListDeployments(r.Context())
	if err != nil {
		return err
	}
	byNode := map[string][]*store.Deployment{}
	for _, d := range all {
		for _, r := range d.Replicas {
			byNode[r.NodeID] = append(byNode[r.NodeID], d)
		}
	}
	out := make([]core.NodeView, 0, len(ns))
	for _, n := range ns {
		out = append(out, a.Core.NodeView(n, byNode[n.ID]))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"nodes": out})
	return nil
}

func (a *API) getNode(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	n, err := a.Core.GetNode(r.Context(), ac, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, a.nodeView(r.Context(), n))
	return nil
}

func (a *API) updateNode(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var in core.NodeUpdate
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &in, true); err != nil {
		return err
	}
	n, err := a.Core.UpdateNode(r.Context(), ac, id, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, a.nodeView(r.Context(), n))
	return nil
}

func (a *API) deleteNode(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if err := a.Core.DeleteNode(r.Context(), ac, id, r.URL.Query().Get("force") == "true"); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) revokeNode(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	n, err := a.Core.RevokeNode(r.Context(), ac, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, a.nodeView(r.Context(), n))
	return nil
}

// ---------------------------------------------------------------- enroll tokens

func (a *API) listTokens(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	ts, err := a.Core.ListEnrollTokens(r.Context(), ac)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"enroll_tokens": ts})
	return nil
}

func (a *API) createToken(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	var in core.EnrollTokenInput
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &in, true); err != nil {
		return err
	}
	t, secret, err := a.Core.CreateEnrollToken(r.Context(), ac, in)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"enroll_token": t, "token": secret,
		"ca_fingerprint": pki.FingerprintHex(a.Core.CA.Cert.Raw), "grpc_endpoint": a.Cfg.GRPCEndpoint})
	return nil
}

func (a *API) deleteToken(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if err := a.Core.DeleteEnrollToken(r.Context(), ac, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- settings, audit, usage

func (a *API) getSettings(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	httpx.WriteJSON(w, http.StatusOK, a.Core.Settings())
	return nil
}

func (a *API) putSettings(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	// Start from the current settings so clients that do not know newer
	// fields keep their values.
	s := a.Core.Settings()
	if err := httpx.DecodeJSON(w, r, a.Cfg.MaxBodyBytes, &s, true); err != nil {
		return err
	}
	out, err := a.Core.UpdateSettings(r.Context(), ac, s)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *API) audit(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	q := r.URL.Query()
	f := store.AuditFilter{Limit: 100, ActionPrefix: q.Get("action"), ActorID: q.Get("actor_id")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			return apierr.New(apierr.Validation, "limit must be between 1 and 500")
		}
		f.Limit = n
	}
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return apierr.New(apierr.Validation, "before must be a positive integer")
		}
		f.Before = n
	}
	if len(f.ActionPrefix) > 64 {
		return apierr.New(apierr.Validation, "action too long")
	}
	if f.ActorID != "" && !store.ValidID(f.ActorID) {
		return apierr.New(apierr.Validation, "invalid actor_id")
	}
	es, err := a.Core.ListAudit(r.Context(), ac, f)
	if err != nil {
		return err
	}
	var next *int64
	if len(es) == f.Limit {
		n := es[len(es)-1].ID
		next = &n
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": es, "next_before": next})
	return nil
}

func (a *API) usage(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	q := r.URL.Query()
	now := time.Now().UTC()
	f := store.UsageFilter{From: now.Add(-7 * 24 * time.Hour), To: now, GroupBy: "day", UserID: ac.P.UserID}
	parseT := func(name string, dst *time.Time) error {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return apierr.New(apierr.Validation, "%s must be RFC 3339", name)
			}
			*dst = t
		}
		return nil
	}
	if err := parseT("from", &f.From); err != nil {
		return err
	}
	if err := parseT("to", &f.To); err != nil {
		return err
	}
	if !f.From.Before(f.To) || f.To.Sub(f.From) > 400*24*time.Hour {
		return apierr.New(apierr.Validation, "from must be before to and the range at most 400 days")
	}
	if g := q.Get("group_by"); g != "" {
		if g != "hour" && g != "day" && g != "total" {
			return apierr.New(apierr.Validation, "group_by must be hour, day or total")
		}
		f.GroupBy = g
	}
	for name, dst := range map[string]*string{"deployment_id": &f.DeploymentID, "api_key_id": &f.APIKeyID} {
		if v := q.Get(name); v != "" {
			if !store.ValidID(v) {
				return apierr.New(apierr.Validation, "invalid %s", name)
			}
			*dst = v
		}
	}
	all := q.Get("all") == "true"
	uid := q.Get("user_id")
	if all || (uid != "" && uid != ac.P.UserID) {
		if !ac.P.Can(authz.PermUsageReadAll) {
			return apierr.New(apierr.Forbidden, "insufficient permissions")
		}
		f.UserID = ""
		if uid != "" {
			if !store.ValidID(uid) {
				return apierr.New(apierr.Validation, "invalid user_id")
			}
			f.UserID = uid
		}
	} else if !ac.P.Can(authz.PermUsageReadOwn) {
		return apierr.New(apierr.Forbidden, "insufficient permissions")
	}
	rows, err := a.Core.Store.Q().QueryUsage(r.Context(), f)
	if err != nil {
		return err
	}
	var tot store.UsageRow
	var lat float64
	for _, row := range rows {
		tot.Requests += row.Requests
		tot.Errors += row.Errors
		tot.PromptTokens += row.PromptTokens
		tot.CompletionTokens += row.CompletionTokens
		lat += row.AvgLatencyMS * float64(row.Requests)
		for code, n := range row.ErrorCodes {
			if tot.ErrorCodes == nil {
				tot.ErrorCodes = map[string]int64{}
			}
			tot.ErrorCodes[code] += n
		}
	}
	if tot.Requests > 0 {
		tot.AvgLatencyMS = lat / float64(tot.Requests)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"from": f.From, "to": f.To, "group_by": f.GroupBy, "rows": rows, "totals": tot})
	return nil
}

// ---------------------------------------------------------------- SSE

func (a *API) events(w http.ResponseWriter, r *http.Request, ac core.Actor) error {
	rc := http.NewResponseController(w)
	sub, err := a.Core.Events.Subscribe(ac.P)
	if err != nil {
		e := apierr.New(apierr.RateLimited, "too many open event streams; close other tabs or try again later")
		e.RetryAfter = 30
		return e
	}
	defer a.Core.Events.Unsubscribe(sub)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetReadDeadline(time.Time{})
	write := func(event string, data any) error {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
		if _, err := w.Write([]byte("event: " + event + "\ndata: " + string(b) + "\n\n")); err != nil {
			return err
		}
		return rc.Flush()
	}
	if err := write("hello", map[string]any{}); err != nil {
		return nil
	}
	t := time.NewTicker(a.KeepAlive)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-t.C:
			// Re-validate the credential (M2): a logged-out, disabled,
			// deleted or demoted user, or a deleted/expired key, loses the
			// stream; visibility follows the current role.
			p, err := a.Core.RevalidatePrincipal(r.Context(), a.Core.Events.Principal(sub))
			if err != nil || !p.AllowSurface(authz.SurfaceManagement) {
				return nil
			}
			a.Core.Events.SetPrincipal(sub, p)
			_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return nil
			}
			if rc.Flush() != nil {
				return nil
			}
		case e, ok := <-sub.C:
			if !ok {
				return nil
			}
			p := a.Core.Events.Principal(sub)
			if e.Visible != nil && !e.Visible(p) {
				continue // queued before the principal changed
			}
			if write(e.Type, e.Payload(p)) != nil {
				return nil
			}
		}
	}
}

// sseWriteTimeout bounds one write to an event stream (slow readers are
// dropped).
const sseWriteTimeout = 30 * time.Second

var _ = catalog.ValidID
