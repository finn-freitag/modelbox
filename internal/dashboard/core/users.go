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
		key := &authz.Key{ID: k.ID, AllModels: k.AllModels, DeploymentIDs: k.DeploymentIDs}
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
	if len(in.Scopes) == 0 {
		return nil, "", apierr.New(apierr.Validation, "at least one scope is required")
	}
	var scopes []string
	for _, s := range in.Scopes {
		if !authz.ValidScope(s) {
			return nil, "", apierr.New(apierr.Validation, "unknown scope %q (allowed: inference, mcp, manage)", s)
		}
		if !authz.CanGrantScope(a.P.Role, authz.Scope(s)) {
			return nil, "", apierr.New(apierr.Forbidden, "your role cannot create keys with scope %q", s)
		}
		if !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(c.now()) {
		return nil, "", apierr.New(apierr.Validation, "expires_at must be in the future")
	}
	if r := in.RateLimitPerMinute; r != nil && (*r < 1 || *r > 100000) {
		return nil, "", apierr.New(apierr.Validation, "rate_limit_per_minute must be between 1 and 100000")
	}
	set := c.Settings()
	isAdmin := a.P.Role.AtLeast(authz.RoleAdmin)
	// Non-admins may only tighten the admin's default rate limit (L8).
	if def := set.DefaultRateLimitPerMinute; !isAdmin && def > 0 && in.RateLimitPerMinute != nil && *in.RateLimitPerMinute > def {
		return nil, "", apierr.New(apierr.Validation, "rate_limit_per_minute may not exceed the default of %d requests per minute", def)
	}
	if max := set.MaxAPIKeysPerUser; !isAdmin && max > 0 {
		n, err := c.Store.Q().CountUserAPIKeys(ctx, a.P.UserID)
		if err != nil {
			return nil, "", err
		}
		if n >= max {
			return nil, "", apierr.New(apierr.Conflict, "you already have %d API keys (maximum %d); delete unused keys first", n, max)
		}
	}
	if len(in.DeploymentIDs) > 1000 {
		return nil, "", apierr.New(apierr.Validation, "too many deployment ids")
	}
	ids := []string{}
	for _, id := range in.DeploymentIDs {
		if !store.ValidID(id) {
			return nil, "", apierr.New(apierr.Validation, "invalid deployment id %q", id)
		}
		d, err := c.Store.Q().GetDeployment(ctx, id)
		if err != nil || !a.P.UserCanUse(DeploymentRef(d)) {
			return nil, "", apierr.New(apierr.Validation, "deployment %s does not exist or you cannot use it", id)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	secret, prefix, hash, err := auth.NewAPIKey()
	if err != nil {
		return nil, "", err
	}
	k := &store.APIKey{ID: store.NewID(), UserID: a.P.UserID, UserEmail: a.P.Email, Name: name, Prefix: prefix, Hash: hash,
		Scopes: scopes, AllModels: in.AllModels, DeploymentIDs: ids, ExpiresAt: in.ExpiresAt, RateLimitPerMinute: in.RateLimitPerMinute}
	if err := c.Store.Q().CreateAPIKey(ctx, k); err != nil {
		return nil, "", err
	}
	c.Audit(ctx, a, "api_key.create", "api_key", k.ID, map[string]any{"name": name, "scopes": scopes, "all_models": in.AllModels, "deployments": ids})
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
