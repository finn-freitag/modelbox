package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"regexp"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/drivers/ollama"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// DeploymentHeader names the deployment a proxied request is for. The
// dashboard MUST set it on every inference request; the node routes and
// authorizes the request by it and strips it before forwarding.
const DeploymentHeader = "X-Modelbox-Deployment"

// RequestBodyValidator is implemented by drivers whose request bodies name
// the model (ollama). The proxy buffers the body (up to the body limit) and
// rejects the request unless the validator accepts it.
type RequestBodyValidator interface {
	ValidateRequestBody(d *drivers.Deployment, upstreamPath string, body []byte) error
}

// InferenceGate is implemented by drivers that must prepare the backend for
// a deployment before each request (whispercpp: load the model). release is
// called when the response has been forwarded completely.
type InferenceGate interface {
	AcquireInference(ctx context.Context, d *drivers.Deployment) (release func(), err error)
}

// InferenceHandler is implemented by drivers that answer inference requests
// themselves instead of having them proxied to the backend (sdcpp: a job is
// submitted, polled and cancelled). Access checks, body limit and timeout have
// been applied.
type InferenceHandler interface {
	ServeInference(w http.ResponseWriter, r *http.Request, d *drivers.Deployment)
}

// DeploymentLookup resolves deployment ids (implemented by Reconciler).
type DeploymentLookup interface {
	// Lookup returns the spec, whether it is READY, and whether it exists.
	Lookup(id string) (spec *modelboxv1.Deployment, ready, ok bool)
}

var deploymentIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// Proxy is the inference reverse proxy served on :7444 (behind mTLS that
// only admits the dashboard).
//
// Request format: POST /d/{driver}/{upstream path} with header
// X-Modelbox-Deployment: <deployment id>. The upstream path must be in the
// driver's AllowedPaths (exact match); the query string is dropped. The
// deployment must exist, belong to {driver} and be READY.
type Proxy struct {
	log     *slog.Logger
	lookup  DeploymentLookup
	drivers map[string]drivers.Driver
	allowed map[string]map[string]bool
	proxies map[string]*httputil.ReverseProxy
	maxBody int64
	timeout time.Duration
}

// NewProxy builds the proxy. transport may be nil (a default without
// response timeouts is used; streaming responses are bounded by timeout).
func NewProxy(log *slog.Logger, lookup DeploymentLookup, drvs map[string]drivers.Driver, maxBody int64, timeout time.Duration, transport http.RoundTripper) *Proxy {
	if transport == nil {
		transport = &http.Transport{
			Proxy:               nil,
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 32,
			IdleConnTimeout:     90 * time.Second,
			DisableCompression:  true, // pass encodings through untouched
		}
	}
	p := &Proxy{
		log: log, lookup: lookup, drivers: drvs, maxBody: maxBody, timeout: timeout,
		allowed: map[string]map[string]bool{}, proxies: map[string]*httputil.ReverseProxy{},
	}
	for name, d := range drvs {
		set := map[string]bool{}
		for _, ap := range d.AllowedPaths() {
			set[ap] = true
		}
		p.allowed[name] = set
		target := d.ProxyTarget()
		p.proxies[name] = &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				upstream := upstreamPathFrom(pr.In.Context())
				pr.Out.URL.Scheme = target.Scheme
				pr.Out.URL.Host = target.Host
				pr.Out.URL.Path = strings.TrimRight(target.Path, "/") + upstream
				pr.Out.URL.RawPath = ""
				pr.Out.URL.RawQuery = ""
				pr.Out.Host = target.Host
				h := pr.Out.Header
				// Never forward caller credentials or modelbox routing headers.
				for _, k := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", DeploymentHeader} {
					h.Del(k)
				}
				for k := range h {
					if strings.HasPrefix(strings.ToLower(k), "x-modelbox-") {
						h.Del(k)
					}
				}
				h.Set("User-Agent", "modelbox-node")
			},
			Transport:     transport,
			FlushInterval: -1, // flush every write: token streaming
			ModifyResponse: func(resp *http.Response) error {
				resp.Header.Del("Set-Cookie")
				return nil
			},
			ErrorHandler: p.upstreamError,
			ErrorLog:     slog.NewLogLogger(log.Handler(), slog.LevelDebug),
		}
	}
	return p
}

type upstreamKey struct{}

func upstreamPathFrom(ctx context.Context) string {
	s, _ := ctx.Value(upstreamKey{}).(string)
	return s
}

func apiError(w http.ResponseWriter, status int, code, msg string) {
	drivers.WriteError(w, status, code, msg)
}

func (p *Proxy) upstreamError(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		apiError(w, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("request body exceeds %d bytes", p.maxBody))
	case errors.Is(r.Context().Err(), context.DeadlineExceeded):
		apiError(w, http.StatusGatewayTimeout, "upstream_timeout", "request timed out")
	case r.Context().Err() != nil:
		// Client went away; nothing useful to send.
		w.WriteHeader(499)
	default:
		p.log.Warn("upstream error", "path", r.URL.Path, "err", err)
		apiError(w, http.StatusBadGateway, "upstream_unavailable", "model backend unavailable")
	}
}

// statusWriter records the status code; Unwrap keeps Flush working through
// http.ResponseController.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

func (s *statusWriter) Flush() {
	_ = http.NewResponseController(s.ResponseWriter).Flush()
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// ServeHTTP implements http.Handler.
func (p *Proxy) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	start := time.Now()
	w := &statusWriter{ResponseWriter: rw}
	depID := r.Header.Get(DeploymentHeader)
	defer func() {
		p.log.Debug("inference request", "path", r.URL.Path, "deployment", depID, "status", w.status,
			"bytes", w.bytes, "took", time.Since(start).Round(time.Millisecond))
	}()
	p.serve(w, r, depID)
}

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request, depID string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		apiError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only POST is allowed")
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/d/")
	if !ok {
		apiError(w, http.StatusNotFound, "not_found", "unknown path")
		return
	}
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		apiError(w, http.StatusNotFound, "not_found", "unknown path")
		return
	}
	driverName, upstream := rest[:slash], rest[slash:]
	drv, ok := p.drivers[driverName]
	if !ok {
		apiError(w, http.StatusNotFound, "unknown_driver", "driver not enabled on this node")
		return
	}
	if !p.allowed[driverName][upstream] {
		apiError(w, http.StatusNotFound, "path_not_allowed", "path not allowed for this driver")
		return
	}
	if r.Header.Get("Upgrade") != "" {
		apiError(w, http.StatusBadRequest, "upgrade_not_allowed", "protocol upgrades are not allowed")
		return
	}
	if len(r.Header.Values(DeploymentHeader)) != 1 || !deploymentIDRe.MatchString(depID) {
		apiError(w, http.StatusBadRequest, "deployment_header_missing", "exactly one valid "+DeploymentHeader+" header is required")
		return
	}
	spec, ready, exists := p.lookup.Lookup(depID)
	if !exists {
		apiError(w, http.StatusNotFound, "deployment_not_found", "deployment not found on this node")
		return
	}
	if spec.GetDriver() != driverName {
		apiError(w, http.StatusBadRequest, "driver_mismatch", "deployment does not belong to driver "+driverName)
		return
	}
	if !ready {
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusServiceUnavailable, "deployment_not_ready", "deployment is not ready")
		return
	}
	if r.ContentLength > p.maxBody {
		apiError(w, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("request body exceeds %d bytes", p.maxBody))
		return
	}

	ctx := context.WithValue(r.Context(), upstreamKey{}, upstream)
	if p.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
	}
	r = r.WithContext(ctx)

	if h, ok := drv.(InferenceHandler); ok {
		r.Body = http.MaxBytesReader(w, r.Body, p.maxBody)
		h.ServeInference(w, r, spec)
		return
	}

	if v, ok := drv.(RequestBodyValidator); ok {
		if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
			apiError(w, http.StatusUnsupportedMediaType, "unsupported_encoding", "compressed request bodies are not supported")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, p.maxBody+1))
		if err != nil {
			if ctx.Err() == nil {
				apiError(w, http.StatusBadRequest, "bad_request", "cannot read request body")
			}
			return
		}
		if int64(len(body)) > p.maxBody {
			apiError(w, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("request body exceeds %d bytes", p.maxBody))
			return
		}
		if err := v.ValidateRequestBody(spec, upstream, body); err != nil {
			if errors.Is(err, ollama.ErrModelMismatch) {
				apiError(w, http.StatusForbidden, "model_not_allowed", err.Error())
			} else {
				apiError(w, http.StatusBadRequest, "invalid_request", err.Error())
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Transfer-Encoding")
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, p.maxBody)
	}

	if g, ok := drv.(InferenceGate); ok {
		release, err := g.AcquireInference(ctx, spec)
		if err != nil {
			if ctx.Err() != nil {
				p.upstreamError(w, r, err)
				return
			}
			p.log.Warn("cannot prepare backend", "deployment", depID, "err", err)
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusServiceUnavailable, "model_load_failed", "model backend could not load the model")
			return
		}
		defer release()
	}
	p.proxies[driverName].ServeHTTP(w, r)
}
