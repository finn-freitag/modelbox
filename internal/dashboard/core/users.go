package core

import (
	"context"
	"errors"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/auth"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/pki"
)

// Principal builds the principal of a user (session) or user+key.
func Principal(u *store.User, k *store.APIKey, sessionHash string) *authz.Principal {
	p := &authz.Principal{UserID: u.ID, Email: u.Email, Role: authz.Role(u.Role), SessionHash: sessionHash}
	if k != nil {
		key := &authz.Key{ID: k.ID, AllModels: k.AllModels, DeploymentIDs: k.DeploymentIDs, ModelRateLimits: k.ModelRateLimits}
		for _, s := range k.Scopes {
			key.Scopes = append(key.Scopes, authz.Scope(s))
		}
		p.Key = key
	}
	return p
}

// ---------------------------------------------------------------- authentication

// Login verifies credentials and creates a session. It returns the session
// token (cookie value). Unknown users and wrong passwords are
// indistinguishable (dummy hash comparison).
func (c *Core) Login(ctx context.Context, email, password, ip, ua string) (*store.User, string, error) {
	email = strings.TrimSpace(email)
	u, err := c.Store.Q().GetUserByEmail(ctx, email)
	if err != nil && !errors.Is(err, apierr.ErrNotFound) {
		return nil, "", err
	}
	hash := ""
	if u != nil {
		hash = u.PasswordHash
	}
	ok := auth.CheckPassword(ctx, hash, password)
	if !ok || u == nil || u.Disabled || !authz.Role(u.Role).Valid() {
		c.Audit(ctx, Actor{IP: ip}, "auth.login_failed", "user", "", map[string]any{"email": trimLen(email, 254)})
		return nil, "", apierr.New(apierr.Unauthorized, "invalid e-mail or password")
	}
	token, th, err := auth.NewSessionToken()
	if err != nil {
		return nil, "", err
	}
	if err := c.Store.Q().CreateSession(ctx, th, u.ID, c.now().Add(c.Cfg.SessionAbsolute), ip, ua); err != nil {
		return nil, "", err
	}
	_ = c.Store.Q().TouchLogin(ctx, u.ID)
	c.Audit(ctx, Actor{P: Principal(u, nil, th), IP: ip}, "auth.login", "user", u.ID, nil)
	return u, token, nil
}

// Logout deletes the session and ends its event streams.
func (c *Core) Logout(ctx context.Context, a Actor) error {
	if a.P.SessionHash == "" {
		return nil
	}
	c.Audit(ctx, a, "auth.logout", "user", a.P.UserID, nil)
	if err := c.Store.Q().DeleteSession(ctx, a.P.SessionHash); err != nil {
		return err
	}
	c.closeStreams(func(p *authz.Principal) bool { return p.SessionHash == a.P.SessionHash })
	return nil
}

// closeStreams ends the SSE event streams of matching principals.
func (c *Core) closeStreams(match func(p *authz.Principal) bool) {
	if c.Events != nil {
		if n := c.Events.Close(match); n > 0 {
			c.Log.Debug("closed event streams", "count", n)
		}
	}
}

// RevalidatePrincipal re-resolves the credential behind p (session hash or
// API key id) without extending the session. Long-lived streams call it
// periodically; it fails with apierr.ErrNotFound when the session ended, the
// key was deleted or expired, or the user was disabled or deleted. The
// returned principal carries the user's current role.
func (c *Core) RevalidatePrincipal(ctx context.Context, p *authz.Principal) (*authz.Principal, error) {
	switch {
	case p.Key != nil:
		k, u, err := c.Store.Q().APIKeyByID(ctx, p.Key.ID)
		if err != nil {
			return nil, err
		}
		return Principal(u, k, ""), nil
	case p.SessionHash != "":
		u, err := c.Store.Q().SessionUserPeek(ctx, p.SessionHash, c.Cfg.SessionIdle)
		if err != nil {
			return nil, err
		}
		if u.MustChangePassword {
			return nil, apierr.ErrNotFound
		}
		return Principal(u, nil, p.SessionHash), nil
	}
	return nil, apierr.ErrNotFound
}

// SessionPrincipal resolves a session cookie value.
func (c *Core) SessionPrincipal(ctx context.Context, token string) (*authz.Principal, *store.User, error) {
	if token == "" || len(token) > 128 {
		return nil, nil, apierr.ErrNotFound
	}
	h := pki.TokenHash(token)
	u, err := c.Store.Q().SessionUser(ctx, h, c.Cfg.SessionIdle)
	if err != nil {
		return nil, nil, err
	}
	return Principal(u, nil, h), u, nil
}

// KeyPrincipal resolves an API key; it also records last use (batched by
// the caller via TouchKey).
func (c *Core) KeyPrincipal(ctx context.Context, key string) (*authz.Principal, *store.APIKey, error) {
	h, err := auth.ParseAPIKey(key)
	if err != nil {
		return nil, nil, apierr.ErrNotFound
	}
	k, u, err := c.Store.Q().APIKeyByHash(ctx, h)
	if err != nil {
		return nil, nil, err
	}
	return Principal(u, k, ""), k, nil
}

// ChangePassword changes the own password (session only) and revokes the
// user's other sessions.
func (c *Core) ChangePassword(ctx context.Context, a Actor, current, next string) error {
	if a.P.ViaKey() {
		return apierr.New(apierr.Forbidden, "API keys cannot change passwords")
	}
	u, err := c.Store.Q().GetUser(ctx, a.P.UserID)
	if err != nil {
		return err
	}
	if !auth.CheckPassword(ctx, u.PasswordHash, current) {
		c.Audit(ctx, a, "auth.change_password_failed", "user", u.ID, nil)
		return apierr.New(apierr.Validation, "current password is wrong").WithDetails(map[string]any{"fields": map[string]string{"current_password": "wrong password"}})
	}
	if err := auth.ValidatePassword(next); err != nil {
		return apierr.New(apierr.Validation, "%v", err)
	}
	if u.PasswordHash, err = auth.HashPassword(ctx, next); err != nil {
		return err
	}
	u.MustChangePassword = false
	if err := c.Store.Q().UpdateUser(ctx, u); err != nil {
		return err
	}
	_ = c.Store.Q().DeleteUserSessions(ctx, u.ID, a.P.SessionHash)
	c.closeStreams(func(p *authz.Principal) bool {
		return p.UserID == u.ID && p.Key == nil && p.SessionHash != a.P.SessionHash
	})
	c.Audit(ctx, a, "auth.change_password", "user", u.ID, nil)
	return nil
}

// ---------------------------------------------------------------- users

// UserInput is a create/update request.
type UserInput struct {
	Email    *string
	Name     *string
	Role     *string
	Disabled *bool
	Password *string
}

func validEmail(s string) bool {
	if len(s) > 254 || len(s) < 3 {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && a.Name == ""
}

func sessionRequired(what string) error {
	return apierr.New(apierr.Forbidden, "%s requires an interactive session; API keys cannot do it", what).
		WithDetails(map[string]any{"session_required": true})
}

// ListUsers returns users (admins) or a reduced view for installers.
func (c *Core) ListUsers(ctx context.Context, a Actor) ([]*store.User, error) {
	if !a.P.Can(authz.PermUsersManage) && !a.P.Can(authz.PermDeploymentsCreate) {
		return nil, forbidden()
	}
	return c.Store.Q().ListUsers(ctx)
}

// GetUser returns one user (admin).
func (c *Core) GetUser(ctx context.Context, a Actor, id string) (*store.User, error) {
	if !a.P.Can(authz.PermUsersManage) {
		return nil, forbidden()
	}
	return c.Store.Q().GetUser(ctx, id)
}

// CreateUser creates a user (admin).
func (c *Core) CreateUser(ctx context.Context, a Actor, in UserInput) (*store.User, error) {
	if !a.P.Can(authz.PermUsersManage) {
		return nil, forbidden()
	}
	if a.P.ViaKey() {
		return nil, sessionRequired("creating users")
	}
	u := &store.User{ID: store.NewID()}
	if in.Email == nil || !validEmail(strings.TrimSpace(*in.Email)) {
		return nil, apierr.New(apierr.Validation, "a valid e-mail address is required")
	}
	u.Email = strings.TrimSpace(*in.Email)
	if in.Name != nil {
		u.Name = trimLen(*in.Name, 100)
	}
	if in.Role == nil || !authz.Role(*in.Role).Valid() {
		return nil, apierr.New(apierr.Validation, "role must be one of user, installer, admin")
	}
	u.Role = *in.Role
	if in.Disabled != nil {
		u.Disabled = *in.Disabled
	}
	if in.Password == nil {
		return nil, apierr.New(apierr.Validation, "password is required")
	}
	if err := auth.ValidatePassword(*in.Password); err != nil {
		return nil, apierr.New(apierr.Validation, "%v", err)
	}
	var err error
	if u.PasswordHash, err = auth.HashPassword(ctx, *in.Password); err != nil {
		return nil, err
	}
	if err := c.Store.Q().CreateUser(ctx, u); err != nil {
		if errors.Is(err, apierr.ErrConflict) {
			return nil, apierr.New(apierr.Conflict, "a user with this e-mail already exists")
		}
		return nil, err
	}
	c.Audit(ctx, a, "user.create", "user", u.ID, map[string]any{"email": u.Email, "role": u.Role})
	return u, nil
}

// UpdateUser changes a user (admin). The last enabled admin cannot be
// demoted or disabled.
func (c *Core) UpdateUser(ctx context.Context, a Actor, id string, in UserInput) (*store.User, error) {
	if !a.P.Can(authz.PermUsersManage) {
		return nil, forbidden()
	}
	if a.P.ViaKey() {
		// A leaked manage key must not be turned into a persistent
		// interactive account (L4).
		switch {
		case in.Role != nil:
			return nil, sessionRequired("changing roles")
		case in.Password != nil:
			return nil, sessionRequired("setting passwords")
		case in.Disabled != nil && !*in.Disabled:
			return nil, sessionRequired("enabling users")
		}
	}
	var out *store.User
	revokeSessions, revokeKeys, closeAll := false, false, false
	var revokedKeys []string
	detail := map[string]any{}
	err := c.Store.Tx(ctx, func(q *store.Q) error {
		admins, err := q.LockAdmins(ctx)
		if err != nil {
			return err
		}
		u, err := q.GetUser(ctx, id)
		if err != nil {
			return err
		}
		wasAdmin := u.Role == string(authz.RoleAdmin) && !u.Disabled
		if in.Name != nil {
			u.Name = trimLen(*in.Name, 100)
		}
		if in.Role != nil {
			if !authz.Role(*in.Role).Valid() {
				return apierr.New(apierr.Validation, "role must be one of user, installer, admin")
			}
			if u.Role != *in.Role {
				detail["role"] = map[string]string{"old": u.Role, "new": *in.Role}
				closeAll = true
			}
			u.Role = *in.Role
		}
		if in.Disabled != nil {
			if *in.Disabled && !u.Disabled {
				revokeSessions = true
			}
			if u.Disabled != *in.Disabled {
				detail["disabled"] = *in.Disabled
			}
			u.Disabled = *in.Disabled
		}
		if in.Password != nil {
			if err := auth.ValidatePassword(*in.Password); err != nil {
				return apierr.New(apierr.Validation, "%v", err)
			}
			if u.PasswordHash, err = auth.HashPassword(ctx, *in.Password); err != nil {
				return err
			}
			revokeSessions = true
			self := id == a.P.UserID
			u.MustChangePassword = !self
			// An admin reset means the account may be compromised: revoke the
			// user's API keys too (L9). Setting the own password keeps keys.
			revokeKeys = !self
			detail["password_reset"] = true
		}
		isAdmin := u.Role == string(authz.RoleAdmin) && !u.Disabled
		if wasAdmin && !isAdmin && len(admins) <= 1 {
			return apierr.New(apierr.Conflict, "the last enabled admin cannot be demoted or disabled")
		}
		if err := q.UpdateUser(ctx, u); err != nil {
			return err
		}
		if revokeSessions {
			keep := ""
			if id == a.P.UserID {
				keep = a.P.SessionHash
			}
			if err := q.DeleteUserSessions(ctx, u.ID, keep); err != nil {
				return err
			}
		}
		if revokeKeys {
			if revokedKeys, err = q.DeleteUserAPIKeys(ctx, u.ID); err != nil {
				return err
			}
			detail["api_keys_revoked"] = len(revokedKeys)
		}
		out = u
		return nil
	})
	if err != nil {
		return nil, err
	}
	if revokeSessions || revokeKeys || closeAll {
		c.closeStreams(func(p *authz.Principal) bool {
			return p.UserID == id && (p.SessionHash == "" || id != a.P.UserID || p.SessionHash != a.P.SessionHash)
		})
	}
	action := "user.update"
	if _, ok := detail["role"]; ok {
		action = "user.role_change"
	}
	c.Audit(ctx, a, action, "user", id, detail)
	return out, nil
}

// DeleteUser deletes a user (admin); not the last admin, not oneself.
func (c *Core) DeleteUser(ctx context.Context, a Actor, id string) error {
	if !a.P.Can(authz.PermUsersManage) {
		return forbidden()
	}
	if id == a.P.UserID {
		return apierr.New(apierr.Conflict, "you cannot delete your own account")
	}
	var email string
	err := c.Store.Tx(ctx, func(q *store.Q) error {
		admins, err := q.LockAdmins(ctx)
		if err != nil {
			return err
		}
		u, err := q.GetUser(ctx, id)
		if err != nil {
			return err
		}
		email = u.Email
		if slices.Contains(admins, id) && len(admins) <= 1 {
			return apierr.New(apierr.Conflict, "the last enabled admin cannot be deleted")
		}
		return q.DeleteUser(ctx, id)
	})
	if err != nil {
		return err
	}
	c.Events.CloseUser(id)
	c.Audit(ctx, a, "user.delete", "user", id, map[string]any{"email": email})
	return nil
}

// ---------------------------------------------------------------- API keys

// APIKeyInput is a key creation request.
type APIKeyInput struct {
	Name               string
	Scopes             []string
	AllModels          bool
	DeploymentIDs      []string
	ExpiresAt          *time.Time
	RateLimitPerMinute *int
	ModelRateLimits    map[string]int // deployment id -> requests per minute
}

// CreateAPIKey creates a key for the actor (session only).
func (c *Core) CreateAPIKey(ctx context.Context, a Actor, in APIKeyInput) (*store.APIKey, string, error) {
	if !a.P.Can(authz.PermAPIKeysManageOwn) {
		return nil, "", forbidden()
	}
	if a.P.ViaKey() {
		return nil, "", apierr.New(apierr.Forbidden, "API keys cannot create API keys")
	}
	name := trimLen(in.Name, 100)
	if name == "" {
		return nil, "", apierr.New(apierr.Validation, "name is required")
	}
	scopes, err := keyScopes(a.P, in.Scopes)
	if err != nil {
		return nil, "", err
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(c.now()) {
		return nil, "", apierr.New(apierr.Validation, "expires_at must be in the future")
	}
	if in.RateLimitPerMinute != nil {
		if err := c.checkKeyRateLimit(a, "rate_limit_per_minute", *in.RateLimitPerMinute); err != nil {
			return nil, "", err
		}
	}
	isAdmin := a.P.Role.AtLeast(authz.RoleAdmin)
	if max := c.Settings().MaxAPIKeysPerUser; !isAdmin && max > 0 {
		n, err := c.Store.Q().CountUserAPIKeys(ctx, a.P.UserID)
		if err != nil {
			return nil, "", err
		}
		if n >= max {
			return nil, "", apierr.New(apierr.Conflict, "you already have %d API keys (maximum %d); delete unused keys first", n, max)
		}
	}
	ids, err := c.keyDeployments(ctx, a.P, in.DeploymentIDs)
	if err != nil {
		return nil, "", err
	}
	limits, err := c.keyModelLimits(ctx, a, a.P, in.ModelRateLimits, nil)
	if err != nil {
		return nil, "", err
	}
	secret, prefix, hash, err := auth.NewAPIKey()
	if err != nil {
		return nil, "", err
	}
	k := &store.APIKey{ID: store.NewID(), UserID: a.P.UserID, UserEmail: a.P.Email, Name: name, Prefix: prefix, Hash: hash,
		Scopes: scopes, AllModels: in.AllModels, DeploymentIDs: ids, ExpiresAt: in.ExpiresAt, RateLimitPerMinute: in.RateLimitPerMinute, ModelRateLimits: limits}
	if err := c.Store.Q().CreateAPIKey(ctx, k); err != nil {
		return nil, "", err
	}
	c.Audit(ctx, a, "api_key.create", "api_key", k.ID, map[string]any{"name": name, "scopes": scopes, "all_models": in.AllModels, "deployments": ids,
		"rate_limit_per_minute": k.RateLimitPerMinute, "model_rate_limits": k.ModelRateLimits})
	return k, secret, nil
}

// keyScopes validates the scopes of a key owned by owner.
func keyScopes(owner *authz.Principal, in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, apierr.New(apierr.Validation, "at least one scope is required")
	}
	var scopes []string
	for _, s := range in {
		if !authz.ValidScope(s) {
			return nil, apierr.New(apierr.Validation, "unknown scope %q (allowed: inference, mcp, manage)", s)
		}
		if !authz.CanGrantScope(owner.Role, authz.Scope(s)) {
			return nil, apierr.New(apierr.Forbidden, "the key owner's role cannot have keys with scope %q", s)
		}
		if !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	return scopes, nil
}

// checkKeyRateLimit validates a key rate limit (general or for one model)
// set by the actor; field names it in errors.
func (c *Core) checkKeyRateLimit(a Actor, field string, r int) error {
	if r < 1 || r > 100000 {
		return apierr.New(apierr.Validation, "%s must be between 1 and 100000", field)
	}
	// Non-admins may only tighten the admin's default rate limit (L8).
	if def := c.Settings().DefaultRateLimitPerMinute; !a.P.Role.AtLeast(authz.RoleAdmin) && def > 0 && r > def {
		return apierr.New(apierr.Validation, "%s may not exceed the default of %d requests per minute", field, def)
	}
	return nil
}

// keyModelLimits validates the per-model rate limits of a key owned by
// owner. Entries equal to old (the stored limits) are not checked against
// the default again, so users can edit keys whose limits an admin raised;
// stored entries of models that are gone or no longer usable are dropped.
func (c *Core) keyModelLimits(ctx context.Context, a Actor, owner *authz.Principal, in, old map[string]int) (map[string]int, error) {
	if len(in) > 1000 {
		return nil, apierr.New(apierr.Validation, "too many model_rate_limits")
	}
	out := make(map[string]int, len(in))
	for id, r := range in {
		prev, stored := old[id]
		ids, err := c.keyDeployments(ctx, owner, []string{id})
		if err != nil {
			if stored {
				continue
			}
			return nil, err
		}
		if !stored || prev != r {
			if err := c.checkKeyRateLimit(a, "model_rate_limits."+id, r); err != nil {
				return nil, err
			}
		}
		out[ids[0]] = r
	}
	return out, nil
}

// keyDeployments validates the deployment list of a key owned by owner.
func (c *Core) keyDeployments(ctx context.Context, owner *authz.Principal, in []string) ([]string, error) {
	if len(in) > 1000 {
		return nil, apierr.New(apierr.Validation, "too many deployment ids")
	}
	ids := []string{}
	for _, id := range in {
		if !store.ValidID(id) {
			return nil, apierr.New(apierr.Validation, "invalid deployment id %q", id)
		}
		d, err := c.Store.Q().GetDeployment(ctx, id)
		if err != nil || !owner.UserCanUse(DeploymentRef(d)) {
			return nil, apierr.New(apierr.Validation, "deployment %s does not exist or the key owner cannot use it", id)
		}
		if !slices.Contains(ids, d.ID) {
			ids = append(ids, d.ID)
		}
	}
	return ids, nil
}

// APIKeyUpdate changes a key; nil fields stay unchanged. ClearExpiry and
// ClearRateLimit remove the expiry / own rate limit.
type APIKeyUpdate struct {
	Name               *string
	Scopes             []string // nil = unchanged
	AllModels          *bool
	DeploymentIDs      []string // nil = unchanged
	ExpiresAt          *time.Time
	ClearExpiry        bool
	RateLimitPerMinute *int
	ClearRateLimit     bool
	ModelRateLimits    map[string]int // replaces all entries; nil = unchanged
}

// editableKey loads a key the actor may manage (sessions only) and the
// principal of its owner.
func (c *Core) editableKey(ctx context.Context, a Actor, id, what string) (*store.APIKey, *authz.Principal, error) {
	if a.P.ViaKey() {
		return nil, nil, apierr.New(apierr.Forbidden, "API keys cannot %s API keys", what)
	}
	k, err := c.Store.Q().GetAPIKey(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if !a.P.CanManageKey(k.UserID) {
		if a.P.Can(authz.PermAPIKeysManageOwn) {
			return nil, nil, apierr.ErrNotFound // do not reveal other users' keys
		}
		return nil, nil, forbidden()
	}
	owner := a.P
	if k.UserID != a.P.UserID {
		u, err := c.Store.Q().GetUser(ctx, k.UserID)
		if err != nil {
			return nil, nil, err
		}
		owner = Principal(u, nil, "")
	}
	return k, owner, nil
}

// UpdateAPIKey edits a key's name, scopes, models, expiry and rate limits
// (own keys, or any for admins; sessions only). The secret stays the same.
// Event streams opened with the key are closed when its access changed.
func (c *Core) UpdateAPIKey(ctx context.Context, a Actor, id string, in APIKeyUpdate) (*store.APIKey, error) {
	k, owner, err := c.editableKey(ctx, a, id, "edit")
	if err != nil {
		return nil, err
	}
	old := *k
	if in.Name != nil {
		if k.Name = trimLen(*in.Name, 100); k.Name == "" {
			return nil, apierr.New(apierr.Validation, "name is required")
		}
	}
	if in.Scopes != nil {
		if k.Scopes, err = keyScopes(owner, in.Scopes); err != nil {
			return nil, err
		}
	}
	if in.AllModels != nil {
		k.AllModels = *in.AllModels
	}
	if in.DeploymentIDs != nil {
		if k.DeploymentIDs, err = c.keyDeployments(ctx, owner, in.DeploymentIDs); err != nil {
			return nil, err
		}
	}
	switch {
	case in.ClearExpiry:
		k.ExpiresAt = nil
	case in.ExpiresAt != nil:
		if !in.ExpiresAt.After(c.now()) {
			return nil, apierr.New(apierr.Validation, "expires_at must be in the future")
		}
		k.ExpiresAt = in.ExpiresAt
	}
	switch {
	case in.ClearRateLimit:
		k.RateLimitPerMinute = nil
	case in.RateLimitPerMinute != nil:
		// An unchanged value (e.g. raised by an admin) may be sent back.
		if old.RateLimitPerMinute == nil || *old.RateLimitPerMinute != *in.RateLimitPerMinute {
			if err := c.checkKeyRateLimit(a, "rate_limit_per_minute", *in.RateLimitPerMinute); err != nil {
				return nil, err
			}
		}
		k.RateLimitPerMinute = in.RateLimitPerMinute
	}
	if in.ModelRateLimits != nil {
		if k.ModelRateLimits, err = c.keyModelLimits(ctx, a, owner, in.ModelRateLimits, old.ModelRateLimits); err != nil {
			return nil, err
		}
	}
	if err := c.Store.Q().UpdateAPIKey(ctx, k); err != nil {
		return nil, err
	}
	narrowed := !slices.Equal(old.Scopes, k.Scopes) || old.AllModels != k.AllModels || !slices.Equal(old.DeploymentIDs, k.DeploymentIDs) ||
		(k.ExpiresAt != nil && (old.ExpiresAt == nil || k.ExpiresAt.Before(*old.ExpiresAt)))
	if narrowed {
		c.closeStreams(func(p *authz.Principal) bool { return p.Key != nil && p.Key.ID == id })
	}
	c.Audit(ctx, a, "api_key.update", "api_key", id, map[string]any{"name": k.Name, "owner": k.UserID, "scopes": k.Scopes,
		"all_models": k.AllModels, "deployments": k.DeploymentIDs, "expires_at": k.ExpiresAt, "rate_limit_per_minute": k.RateLimitPerMinute,
		"model_rate_limits": k.ModelRateLimits})
	return k, nil
}

// RotateAPIKey replaces a key's secret; the old secret stops working
// immediately. Settings (name, scopes, models, limits) are kept.
func (c *Core) RotateAPIKey(ctx context.Context, a Actor, id string) (*store.APIKey, string, error) {
	k, _, err := c.editableKey(ctx, a, id, "rotate")
	if err != nil {
		return nil, "", err
	}
	secret, prefix, hash, err := auth.NewAPIKey()
	if err != nil {
		return nil, "", err
	}
	if err := c.Store.Q().RotateAPIKey(ctx, id, prefix, hash); err != nil {
		return nil, "", err
	}
	k.Prefix, k.Hash = prefix, hash
	c.closeStreams(func(p *authz.Principal) bool { return p.Key != nil && p.Key.ID == id })
	c.Audit(ctx, a, "api_key.rotate", "api_key", id, map[string]any{"name": k.Name, "owner": k.UserID})
	return k, secret, nil
}

// ListAPIKeys lists own keys, or all keys for admins with all=true.
func (c *Core) ListAPIKeys(ctx context.Context, a Actor, all bool) ([]*store.APIKey, error) {
	if all {
		if !a.P.Can(authz.PermAPIKeysManageAll) {
			return nil, forbidden()
		}
		return c.Store.Q().ListAPIKeys(ctx, "")
	}
	if !a.P.Can(authz.PermAPIKeysManageOwn) {
		return nil, forbidden()
	}
	return c.Store.Q().ListAPIKeys(ctx, a.P.UserID)
}

// DeleteAPIKey revokes a key (own, or any for admins).
func (c *Core) DeleteAPIKey(ctx context.Context, a Actor, id string) error {
	k, err := c.Store.Q().GetAPIKey(ctx, id)
	if err != nil {
		return err
	}
	if !a.P.CanManageKey(k.UserID) {
		if a.P.Can(authz.PermAPIKeysManageOwn) {
			return apierr.ErrNotFound // do not reveal other users' keys
		}
		return forbidden()
	}
	if err := c.Store.Q().DeleteAPIKey(ctx, id); err != nil {
		return err
	}
	c.closeStreams(func(p *authz.Principal) bool { return p.Key != nil && p.Key.ID == id })
	c.Audit(ctx, a, "api_key.delete", "api_key", id, map[string]any{"name": k.Name, "owner": k.UserID})
	return nil
}

// DeploymentRef converts a stored deployment for authorization.
func DeploymentRef(d *store.Deployment) authz.DeploymentRef {
	r := authz.DeploymentRef{ID: d.ID, AvailableToAll: d.AvailableToAll, Grants: d.Grants}
	if d.CreatedBy != nil {
		r.CreatedBy = *d.CreatedBy
	}
	return r
}
