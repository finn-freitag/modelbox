// Package gateway implements the public inference APIs (ARCHITECTURE.md §7):
// the OpenAI-compatible /v1 endpoints and the native per-model API under
// /api/v1/models/{slug}. Requests are translated to the drivers' native APIs
// (ollama /api/chat, /api/generate, /api/embed; whisper.cpp /inference) so
// every driver option can be set per request, and forwarded to the node that
// hosts the deployment (package nodeclient).
//
// Options are merged with options.MergeOptions (template defaults →
// deployment defaults → request) bounded by template ∩ deployment limits and
// node ceilings. Ollama NDJSON streams are converted to OpenAI SSE (or
// normalized NDJSON for the native API) with per-event flushing, keep-alive
// comments and upstream cancellation when the client disconnects. Usage
// (requests, errors, tokens from ollama eval counts, latency) is aggregated
// per hour, key and deployment.
//
// Authentication happens in the API layer; handlers receive the principal.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/auth"
	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
	"github.com/finn-freitag/modelbox/internal/dashboard/config"
	"github.com/finn-freitag/modelbox/internal/dashboard/core"
	"github.com/finn-freitag/modelbox/internal/dashboard/nodeclient"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// Doer sends a request to a node (nodeclient.Client; replaceable in tests).
type Doer interface {
	Do(ctx context.Context, r nodeclient.Request) (*http.Response, error)
}

// Gateway serves inference.
type Gateway struct {
	Core      *core.Core
	Nodes     Doer
	Cfg       *config.Config
	Log       *slog.Logger
	Usage     *Usage
	Queue     *Queue
	limiter   *auth.Limiter
	KeepAlive time.Duration // SSE keep-alive interval (default 15s)

	inflightMu sync.Mutex
	inflight   map[string]int
}

// New returns a gateway.
func New(c *core.Core, nodes Doer, cfg *config.Config, log *slog.Logger, usage *Usage) *Gateway {
	g := &Gateway{Core: c, Nodes: nodes, Cfg: cfg, Log: log, Usage: usage, Queue: NewQueue(), limiter: auth.NewLimiter(), KeepAlive: 15 * time.Second, inflight: map[string]int{}}
	if c != nil {
		c.LoadStats = func(id string) (int, int) {
			s := g.Queue.Stats(id)
			return s.InFlight, s.Queued
		}
	}
	return g
}

// limitKey is the rate/concurrency limiting key of a principal: the API
// key, or the user for web sessions.
func limitKey(p *authz.Principal) string {
	if p.Key != nil {
		return "key:" + p.Key.ID
	}
	return "user:" + p.UserID
}

// RateLimit enforces the request rate for a call to m: the key's limit for
// this model (counted separately per model), else the key's general limit,
// else the default from settings (which also applies to web sessions, per
// user).
func (g *Gateway) RateLimit(p *authz.Principal, m core.Model, keyLimit *int) error {
	limit, bucket, what := g.Core.Settings().DefaultRateLimitPerMinute, limitKey(p), ""
	if p.Key != nil {
		if keyLimit != nil {
			limit = *keyLimit
		}
		if n, ok := p.Key.ModelRateLimits[m.D.ID]; ok {
			limit, bucket, what = n, bucket+":model:"+m.D.ID, fmt.Sprintf(" for model %q", m.D.Slug)
		}
	}
	if ok, wait := g.limiter.Allow(bucket, limit, limit); !ok {
		e := apierr.New(apierr.RateLimited, "rate limit of %d requests per minute exceeded%s", limit, what)
		e.RetryAfter = int(wait/time.Second) + 1
		return e
	}
	return nil
}

// Acquire takes one of the principal's concurrent inference slots: per key
// (setting default_concurrency_per_key; web sessions per user) and per user
// across all keys and sessions (max_concurrency_per_user). The returned
// release must be called when the request ends.
func (g *Gateway) Acquire(p *authz.Principal) (release func(), err error) {
	set := g.Core.Settings()
	type slot struct {
		key   string
		limit int
		what  string
	}
	slots := []slot{{limitKey(p), set.DefaultConcurrencyPerKey, "per key"}, {"total:" + p.UserID, set.MaxConcurrencyPerUser, "per user"}}
	g.inflightMu.Lock()
	defer g.inflightMu.Unlock()
	for _, s := range slots {
		if s.limit > 0 && g.inflight[s.key] >= s.limit {
			e := apierr.New(apierr.RateLimited, "too many concurrent requests (limit %d %s)", s.limit, s.what)
			e.RetryAfter = 1
			return nil, e
		}
	}
	for _, s := range slots {
		g.inflight[s.key]++
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			g.inflightMu.Lock()
			for _, s := range slots {
				if g.inflight[s.key]--; g.inflight[s.key] <= 0 {
					delete(g.inflight, s.key)
				}
			}
			g.inflightMu.Unlock()
		})
	}, nil
}

// ---------------------------------------------------------------- model checks

func hasCap(m core.Model, caps ...catalog.Capability) bool {
	for _, c := range caps {
		if m.D.Template.HasCapability(c) {
			return true
		}
	}
	return false
}

func requireCap(m core.Model, what string, caps ...catalog.Capability) error {
	if !hasCap(m, caps...) {
		return apierr.New(apierr.Validation, "model %q does not support %s", m.D.Slug, what)
	}
	return nil
}

func (g *Gateway) requireReady(m core.Model) error {
	if !g.Core.Ready(m) {
		e := apierr.New(apierr.Unavailable, "model %q is not ready (phase %s%s)", m.D.Slug, m.D.Phase, offline(g, m))
		e.RetryAfter = 5
		return e
	}
	return nil
}

func offline(g *Gateway, m core.Model) string {
	if m.N == nil || !g.Core.Online(m.N.ID) {
		return ", node offline"
	}
	return ""
}

// ---------------------------------------------------------------- options

// MergeOptions merges request options for an endpoint kind and splits them
// by placement. Request options that do not apply to the endpoint are
// rejected; inherited defaults that do not apply are dropped.
func (g *Gateway) MergeOptions(m core.Model, kind string, req options.Values) (map[options.Placement]options.Values, error) {
	return mergeFor(m.D, m.N, kind, req)
}

func mergeFor(d *store.Deployment, n *store.Node, kind string, req options.Values) (map[options.Placement]options.Values, error) {
	for name := range req {
		if spec, ok := options.Lookup(d.Driver, name); ok && !slices.Contains(spec.Applies, kind) {
			return nil, (&apierr.Error{Code: apierr.InvalidOption, Message: "option " + name + " does not apply to " + kind + " requests"}).
				WithDetails(map[string]any{"option": name})
		}
	}
	merged, err := options.MergeRequest(d.Driver, d.Template.Defaults, d.Defaults, req,
		options.IntersectLimits(d.Template.Limits, d.Limits), core.NodeCeilings(n), core.RequestCeilings(d, n))
	if err != nil {
		return nil, core.OptionError("", err)
	}
	for name := range merged {
		if spec, ok := options.Lookup(d.Driver, name); ok && !slices.Contains(spec.Applies, kind) {
			delete(merged, name)
		}
	}
	return options.ByPlacement(d.Driver, merged), nil
}

// ---------------------------------------------------------------- node calls

// nodeErr reads a non-2xx node/backend response into an API error.
func nodeErr(resp *http.Response) error {
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(b, &body)
	msg := strings.TrimSpace(body.Error)
	msg = store.TruncateUTF8(msg, 500)
	switch {
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		return apierr.New(apierr.PayloadTooLarge, "request too large for the node")
	case resp.StatusCode == http.StatusServiceUnavailable, body.Code == "deployment_not_found", body.Code == "deployment_not_ready", body.Code == "model_load_failed", body.Code == "upstream_unavailable":
		e := apierr.New(apierr.Unavailable, "model is not available on its node right now")
		e.RetryAfter = 5
		return e
	case resp.StatusCode == http.StatusGatewayTimeout:
		return apierr.New(apierr.UpstreamTimeout, "model backend timed out")
	case resp.StatusCode == http.StatusTooManyRequests:
		e := apierr.New(apierr.RateLimited, "model backend is busy")
		e.RetryAfter = 2
		return e
	case resp.StatusCode == http.StatusBadRequest && msg != "":
		return apierr.New(apierr.Validation, "backend rejected the request: %s", msg)
	case msg != "" && resp.StatusCode < 500:
		return apierr.New(apierr.UpstreamError, "backend error: %s", msg)
	case msg != "":
		return apierr.New(apierr.UpstreamError, "backend error (%d): %s", resp.StatusCode, msg)
	}
	return apierr.New(apierr.UpstreamError, "backend error (HTTP %d)", resp.StatusCode)
}

// post waits for a backend slot of the deployment (see Queue) and sends the
// request to its node. The slot is released when the response body is
// closed (or on error).
func (g *Gateway) post(ctx context.Context, m core.Model, path, contentType string, body io.Reader) (*http.Response, error) {
	set := g.Core.Settings()
	release, err := g.Queue.Acquire(ctx, m.D.ID, callerFrom(ctx), Slots(m), set.MaxQueuePerModel, time.Duration(set.QueueTimeoutSeconds)*time.Second)
	if err != nil {
		return nil, err
	}
	resp, err := g.send(ctx, m, path, contentType, body)
	if err != nil {
		release()
		return nil, err
	}
	resp.Body = &releaseBody{ReadCloser: resp.Body, release: release}
	return resp, nil
}

type releaseBody struct {
	io.ReadCloser
	release func()
}

func (b *releaseBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

func (g *Gateway) send(ctx context.Context, m core.Model, path, contentType string, body io.Reader) (*http.Response, error) {
	resp, err := g.Nodes.Do(ctx, nodeclient.Request{Node: m.N, DeploymentID: m.D.ID, Driver: m.D.Driver, Path: path, Body: body, ContentType: contentType})
	if err != nil {
		switch {
		case errors.Is(err, nodeclient.ErrRevoked):
			return nil, apierr.New(apierr.Unavailable, "node of model %q is revoked", m.D.Slug)
		case ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
			return nil, apierr.New(apierr.UpstreamTimeout, "node did not answer in time")
		case ctx.Err() != nil:
			return nil, ctx.Err()
		}
		g.Log.Warn("node request failed", "node", m.N.ID, "deployment", m.D.ID, "err", err)
		e := apierr.New(apierr.Unavailable, "node of model %q is unreachable", m.D.Slug)
		e.RetryAfter = 5
		return nil, e
	}
	if resp.StatusCode/100 != 2 {
		return nil, nodeErr(resp)
	}
	return resp, nil
}

// postJSON sends a JSON body to an ollama path.
func (g *Gateway) postJSON(ctx context.Context, m core.Model, path string, body any) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return g.post(ctx, m, path, "application/json", bytes.NewReader(b))
}

// ctxErr reports why ctx ended: an upstream_timeout API error when the
// inference timeout fired, the plain context error when the client went
// away, nil while ctx is still live.
func ctxErr(ctx context.Context) error {
	switch err := ctx.Err(); {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return apierr.New(apierr.UpstreamTimeout, "model did not finish within the inference timeout")
	default:
		return err
	}
}

// withTimeout derives the per-request context.
func (g *Gateway) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if g.Cfg != nil && g.Cfg.InferenceTimeout > 0 {
		return context.WithTimeout(ctx, g.Cfg.InferenceTimeout)
	}
	return context.WithCancel(ctx)
}

// record adds a usage sample; err (nil on success) is stored as an error code.
func (g *Gateway) record(p *authz.Principal, m core.Model, start time.Time, prompt, completion int64, err error) {
	if g.Usage == nil || m.D == nil {
		return
	}
	g.Usage.Add(p, m.D, time.Since(start), prompt, completion, ErrorCode(err))
}

// ClientCanceled is the usage error code of requests the client abandoned
// (disconnected or timed out on its side) before the model answered.
const ClientCanceled = "client_canceled"

// ErrorCode classifies a request error for usage statistics: "" for nil, the
// API error code for *apierr.Error, upstream_timeout when the dashboard's
// inference timeout fired, client_canceled when the caller went away and
// internal for anything else.
func ErrorCode(err error) string {
	var ae *apierr.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &ae):
		return string(ae.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return string(apierr.UpstreamTimeout)
	case errors.Is(err, context.Canceled):
		return ClientCanceled
	}
	return string(apierr.Internal)
}
