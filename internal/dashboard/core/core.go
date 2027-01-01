// Package core is the dashboard application service. It owns the business
// rules that the HTTP API, the gRPC node server, the gateway and the MCP
// server share: users, API keys, deployments (scheduling, revisions, pushes to
// nodes), node lifecycle (enrollment, Hello/Welcome, heartbeats, renewal,
// revocation), settings and the audit log.
//
// Ordering guarantee for the control plane: every change that produces a
// message for a node runs under that node's mutex, covering both the database
// transaction that bumps the node revision and the enqueueing of the message.
// Messages for one node are therefore enqueued in strictly increasing revision
// order, and a Welcome is always enqueued before any later Apply/Remove.
package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/auth"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/catalogsvc"
	"github.com/finn-freitag/modelbox/internal/dashboard/config"
	"github.com/finn-freitag/modelbox/internal/dashboard/events"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
	"github.com/finn-freitag/modelbox/internal/fsutil"
	"github.com/finn-freitag/modelbox/internal/pki"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// RenewalGrace is how long the previous node certificate stays valid after
// a renewal (the node swaps its certificates asynchronously).
const RenewalGrace = 10 * time.Minute

// RenewInterval is the minimum time between two certificate renewals of a
// node.
const RenewInterval = time.Hour

// NodeSession is one connected control stream (implemented by nodesrv).
type NodeSession interface {
	// Send enqueues a message without blocking. It returns false when the
	// queue is full; the session then resets itself and the agent reconnects
	// to receive a fresh Welcome.
	Send(msg *modelboxv1.DashboardMessage) bool
	// Close terminates the stream.
	Close()
}

// Actor is who performs an operation (for authorization and audit).
type Actor struct {
	P  *authz.Principal
	IP string
}

// Core is the application service.
type Core struct {
	Store   *store.Store
	Catalog *catalogsvc.Service
	Events  *events.Broker
	CA      *pki.CA
	Cfg     *config.Config
	Log     *slog.Logger

	// OnNodeChanged is called after a node's certificate or address changed
	// or it was revoked/deleted (the node client drops cached connections).
	OnNodeChanged func(nodeID string)

	// LoadStats reports a deployment's requests running on its backends (per
	// node id) and waiting in the dashboard queue (set by the gateway; may be
	// nil).
	LoadStats func(deploymentID string) (inFlight map[string]int, queued int)

	// createMu serializes scheduling decisions and changes of deployments and
	// their replicas. Taken before node locks.
	createMu sync.Mutex

	locksMu   sync.Mutex
	nodeLocks map[string]*sync.Mutex

	sessMu   sync.Mutex
	sessions map[string]NodeSession

	loadedMu sync.Mutex
	loaded   map[string]loadedModels // node id -> models of the last heartbeat

	advMu       sync.Mutex
	advRejected map[string]string // node id -> last rejected advertise_url (audit once)

	settingsMu sync.RWMutex
	settings   store.Settings

	now func() time.Time
}

// New creates the service and loads settings.
func New(ctx context.Context, st *store.Store, cat *catalogsvc.Service, ev *events.Broker, ca *pki.CA, cfg *config.Config, log *slog.Logger) (*Core, error) {
	c := &Core{Store: st, Catalog: cat, Events: ev, CA: ca, Cfg: cfg, Log: log,
		nodeLocks: map[string]*sync.Mutex{}, sessions: map[string]NodeSession{}, loaded: map[string]loadedModels{}, advRejected: map[string]string{}, now: time.Now}
	s, err := st.Q().GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	c.settings = s
	return c, nil
}

func (c *Core) nodeLock(id string) *sync.Mutex {
	c.locksMu.Lock()
	defer c.locksMu.Unlock()
	m := c.nodeLocks[id]
	if m == nil {
		m = &sync.Mutex{}
		c.nodeLocks[id] = m
	}
	return m
}

// lockNodes locks several nodes in a fixed order (no deadlocks) and returns
// the function that unlocks them and the sorted, distinct ids.
func (c *Core) lockNodes(ids []string) (unlock func(), sorted []string) {
	sorted = slices.Clone(ids)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	locks := make([]*sync.Mutex, 0, len(sorted))
	for _, id := range sorted {
		l := c.nodeLock(id)
		l.Lock()
		locks = append(locks, l)
	}
	return func() {
		for _, l := range locks {
			l.Unlock()
		}
	}, sorted
}

// Online reports whether the node has a control stream.
func (c *Core) Online(nodeID string) bool {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	return c.sessions[nodeID] != nil
}

func (c *Core) session(nodeID string) NodeSession {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	return c.sessions[nodeID]
}

// send enqueues msg for a connected node (no-op when offline; the next
// Welcome carries the full state).
func (c *Core) send(nodeID string, msg *modelboxv1.DashboardMessage) {
	if s := c.session(nodeID); s != nil {
		if !s.Send(msg) {
			c.Log.Warn("node send queue full, resetting stream", "node", nodeID)
		}
	}
}

// disconnect closes the node's stream, if any.
func (c *Core) disconnect(nodeID string) {
	c.sessMu.Lock()
	s := c.sessions[nodeID]
	delete(c.sessions, nodeID)
	c.sessMu.Unlock()
	if s != nil {
		s.Close()
	}
}

// ---------------------------------------------------------------- settings

// Settings returns the cached settings.
func (c *Core) Settings() store.Settings {
	c.settingsMu.RLock()
	defer c.settingsMu.RUnlock()
	return c.settings
}

// UpdateSettings validates and stores settings (admin).
func (c *Core) UpdateSettings(ctx context.Context, a Actor, s store.Settings) (store.Settings, error) {
	if !a.P.Can(authz.PermSettingsManage) {
		return s, forbidden()
	}
	if a.P.ViaKey() {
		return s, sessionRequired("changing settings")
	}
	if s.MaxBinaryInputBytes < 1024 || s.MaxBinaryInputBytes > 256<<20 {
		return s, apierr.New(apierr.Validation, "max_binary_input_bytes must be between 1024 and 268435456")
	}
	if s.DefaultRateLimitPerMinute < 0 || s.DefaultRateLimitPerMinute > 1000000 {
		return s, apierr.New(apierr.Validation, "default_rate_limit_per_minute must be between 0 and 1000000")
	}
	if s.DefaultConcurrencyPerKey < 0 || s.DefaultConcurrencyPerKey > 1000 {
		return s, apierr.New(apierr.Validation, "default_concurrency_per_key must be between 0 and 1000")
	}
	if s.MaxConcurrencyPerUser < 0 || s.MaxConcurrencyPerUser > 10000 {
		return s, apierr.New(apierr.Validation, "max_concurrency_per_user must be between 0 and 10000")
	}
	if s.MaxAPIKeysPerUser < 0 || s.MaxAPIKeysPerUser > 10000 {
		return s, apierr.New(apierr.Validation, "max_api_keys_per_user must be between 0 and 10000")
	}
	if s.DefaultRAMOvercommit == 0 {
		s.DefaultRAMOvercommit = 1
	}
	if s.DefaultRAMOvercommit < 1 || s.DefaultRAMOvercommit > MaxRAMOvercommit {
		return s, apierr.New(apierr.Validation, "default_ram_overcommit must be between 1 and %g", float64(MaxRAMOvercommit))
	}
	if s.MaxQueuePerModel < 0 || s.MaxQueuePerModel > 100000 {
		return s, apierr.New(apierr.Validation, "max_queue_per_model must be between 0 and 100000")
	}
	if s.QueueTimeoutSeconds < 0 || s.QueueTimeoutSeconds > 86400 {
		return s, apierr.New(apierr.Validation, "queue_timeout_seconds must be between 0 and 86400")
	}
	if err := c.Store.Q().PutSettings(ctx, s); err != nil {
		return s, err
	}
	c.settingsMu.Lock()
	old := c.settings
	c.settings = s
	c.settingsMu.Unlock()
	c.Audit(ctx, a, "settings.update", "settings", "", map[string]any{"old": old, "new": s})
	return s, nil
}

// ---------------------------------------------------------------- audit

// Audit records an audit entry; failures are logged, never returned.
func (c *Core) Audit(ctx context.Context, a Actor, action, targetType, targetID string, detail map[string]any) {
	e := &store.AuditEntry{Action: action, TargetType: targetType, TargetID: targetID, IP: a.IP, Detail: detail}
	if a.P != nil && a.P.UserID != "" {
		id := a.P.UserID
		e.ActorID = &id
		e.ActorEmail = a.P.Email
		if a.P.Key != nil {
			if e.Detail == nil {
				e.Detail = map[string]any{}
			}
			e.Detail["api_key_id"] = a.P.Key.ID
		}
	}
	if err := c.Store.Q().InsertAudit(context.WithoutCancel(ctx), e); err != nil {
		c.Log.Error("audit insert failed", "action", action, "err", err)
	}
}

// ListAudit returns audit entries (admin).
func (c *Core) ListAudit(ctx context.Context, a Actor, f store.AuditFilter) ([]*store.AuditEntry, error) {
	if !a.P.Can(authz.PermAuditRead) {
		return nil, forbidden()
	}
	return c.Store.Q().ListAudit(ctx, f)
}

// ---------------------------------------------------------------- bootstrap

// Bootstrap creates the first admin when there are no users and registers
// the pre-shared bootstrap enrollment token, if configured.
func (c *Core) Bootstrap(ctx context.Context) error {
	n, err := c.Store.Q().CountUsers(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		pw := c.Cfg.AdminPassword
		generated := pw == ""
		if generated {
			b := make([]byte, 18)
			if _, err := rand.Read(b); err != nil {
				return err
			}
			pw = base64.RawURLEncoding.EncodeToString(b)
		}
		hash, err := auth.HashPassword(ctx, pw)
		if err != nil {
			return err
		}
		// A password from the environment stays readable in the container
		// config: it has to be replaced at first login too (unless disabled
		// for automation via MODELBOX_ADMIN_PASSWORD_MUST_CHANGE=false).
		mustChange := generated || c.Cfg.AdminPasswordMustChange
		u := &store.User{ID: store.NewID(), Email: c.Cfg.AdminEmail, Name: "Administrator", Role: string(authz.RoleAdmin), PasswordHash: hash, MustChangePassword: mustChange}
		if err := c.Store.Q().CreateUser(ctx, u); err != nil {
			return fmt.Errorf("create first admin: %w", err)
		}
		if generated {
			// Printed once, to stderr, never stored in clear text.
			fmt.Fprintf(os.Stderr, "\n=== modelbox: first admin created ===\n  e-mail:   %s\n  password: %s\nChange it after the first login. This password is shown only once.\n\n", u.Email, pw)
		}
		c.Log.Info("first admin created", "email", u.Email, "generated_password", generated, "must_change_password", mustChange)
		if !generated {
			c.Log.Warn("MODELBOX_ADMIN_PASSWORD is only needed for the first start: remove it from the environment (.env) now that the admin exists")
		}
		c.Audit(ctx, Actor{}, "user.bootstrap", "user", u.ID, map[string]any{"email": u.Email})
	}
	return c.bootstrapEnrollToken(ctx)
}

// bootstrapEnrollToken registers MODELBOX_BOOTSTRAP_ENROLL_TOKEN (the secret
// part of an enrollment token) exactly once: if a token with that hash was
// ever created – used, expired or not – it is not created again, so the
// pre-shared value is single-use forever even though it stays in the
// environment. The full token (with CA fingerprint) is written to
// MODELBOX_BOOTSTRAP_ENROLL_TOKEN_FILE (0600) for a co-located node agent
// while it is still unused.
func (c *Core) bootstrapEnrollToken(ctx context.Context) error {
	secret := c.Cfg.BootstrapEnrollToken
	if secret == "" {
		return nil
	}
	tok, err := pki.ParseEnrollToken(pki.TokenPrefix + "." + c.CA.Fingerprint() + "." + secret)
	if err != nil {
		return errors.New("MODELBOX_BOOTSTRAP_ENROLL_TOKEN must be 32 random bytes, unpadded base64url (43 chars), e.g. `head -c32 /dev/urandom | basenc --base64url | tr -d =`")
	}
	q := c.Store.Q()
	exists, err := q.EnrollTokenExists(ctx, tok.Hash())
	if err != nil {
		return err
	}
	if !exists {
		t := &store.EnrollToken{ID: store.NewID(), Name: "bootstrap (MODELBOX_BOOTSTRAP_ENROLL_TOKEN)", ExpiresAt: c.now().Add(24 * time.Hour), Bootstrap: true}
		if err := q.CreateEnrollToken(ctx, t, tok.Hash()); err != nil {
			return err
		}
		c.Log.Info("bootstrap enrollment token registered (single use, valid 24h)")
		c.Audit(ctx, Actor{}, "enroll_token.bootstrap", "enroll_token", t.ID, nil)
	}
	if f := c.Cfg.BootstrapEnrollTokenFile; f != "" {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			return fmt.Errorf("bootstrap token file: %w", err)
		}
		if err := fsutil.WriteFileAtomic(f, []byte(tok.String()+"\n"), 0o600); err != nil {
			return fmt.Errorf("bootstrap token file: %w", err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- maintenance

// Run performs periodic maintenance until ctx is done: session purge and
// dashboard certificate rotation is done by the caller.
func (c *Core) Run(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := c.Store.Q().PurgeSessions(ctx, c.Cfg.SessionIdle); err != nil && ctx.Err() == nil {
			c.Log.Warn("session purge failed", "err", err)
		} else if n > 0 {
			c.Log.Debug("purged sessions", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func forbidden() error { return apierr.New(apierr.Forbidden, "insufficient permissions") }

// trimLen trims space and truncates s to at most n bytes without splitting
// a UTF-8 sequence (PostgreSQL rejects invalid UTF-8); invalid input bytes are
// replaced.
func trimLen(s string, n int) string {
	return store.TruncateUTF8(strings.TrimSpace(s), n)
}
