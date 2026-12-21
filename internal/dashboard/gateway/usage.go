package gateway

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// Usage aggregates inference usage in memory and flushes it to the hourly
// usage table periodically (and on shutdown). It also batches API key
// last_used_at updates.
type Usage struct {
	store *store.Store
	log   *slog.Logger
	now   func() time.Time

	mu      sync.Mutex
	pending map[usageKey]*store.UsageDelta
	keys    map[string]time.Time
}

type usageKey struct {
	hour       int64
	key, depID string
}

// NewUsage returns an aggregator.
func NewUsage(st *store.Store, log *slog.Logger) *Usage {
	return &Usage{store: st, log: log, now: time.Now, pending: map[usageKey]*store.UsageDelta{}, keys: map[string]time.Time{}}
}

// Add records one request; errCode is "" on success, else the error code
// (see ErrorCode) counted per code next to the error total.
func (u *Usage) Add(p *authz.Principal, d *store.Deployment, latency time.Duration, prompt, completion int64, errCode string) {
	keyID := store.NilUUID
	if p.Key != nil {
		keyID = p.Key.ID
	}
	now := u.now().UTC()
	hour := now.Truncate(time.Hour)
	k := usageKey{hour: hour.Unix(), key: keyID, depID: d.ID}
	u.mu.Lock()
	defer u.mu.Unlock()
	e := u.pending[k]
	if e == nil {
		e = &store.UsageDelta{Hour: hour, APIKeyID: keyID, DeploymentID: d.ID, UserID: p.UserID, Slug: d.Slug}
		u.pending[k] = e
	}
	e.Requests++
	if errCode != "" {
		e.Errors++
		if e.ErrorCodes == nil {
			e.ErrorCodes = map[string]int64{}
		}
		e.ErrorCodes[errCode]++
	}
	e.PromptTokens += prompt
	e.CompletionTokens += completion
	e.LatencyMSSum += latency.Milliseconds()
	if p.Key != nil {
		u.keys[p.Key.ID] = now
	}
}

// TouchKey records key usage without a usage row (any authenticated use,
// e.g. GET /v1/models or MCP list calls); written with the next flush.
func (u *Usage) TouchKey(p *authz.Principal) {
	if p == nil || p.Key == nil {
		return
	}
	u.mu.Lock()
	u.keys[p.Key.ID] = u.now().UTC()
	u.mu.Unlock()
}

// Flush writes pending data.
func (u *Usage) Flush(ctx context.Context) {
	u.mu.Lock()
	deltas := make([]store.UsageDelta, 0, len(u.pending))
	for _, d := range u.pending {
		deltas = append(deltas, *d)
	}
	keys := u.keys
	u.pending = map[usageKey]*store.UsageDelta{}
	u.keys = map[string]time.Time{}
	u.mu.Unlock()
	if err := u.store.Q().AddUsage(ctx, deltas); err != nil {
		u.log.Error("flush usage failed", "rows", len(deltas), "err", err)
	}
	if len(keys) > 0 {
		ids := make([]string, 0, len(keys))
		for id := range keys {
			ids = append(ids, id)
		}
		if err := u.store.Q().TouchAPIKeys(ctx, ids, u.now().UTC()); err != nil {
			u.log.Warn("touch api keys failed", "err", err)
		}
	}
}

// Run flushes every interval until ctx is done, then flushes once more.
func (u *Usage) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			u.Flush(fctx)
			cancel()
			return
		case <-t.C:
			u.Flush(ctx)
		}
	}
}
