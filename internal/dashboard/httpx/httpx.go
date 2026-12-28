// Package httpx contains HTTP helpers shared by the dashboard API, gateway
// and MCP server: request ids, JSON decoding with limits, and the two error
// envelopes ({error, code} and OpenAI's {error:{message,type,param,code}}).
package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyClientIP
)

// RequestIDHeader is set on every response.
const RequestIDHeader = "X-Request-Id"

// NewRequestID returns a random request id.
func NewRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// WithRequestID stores id (and the client IP) in ctx.
func WithRequestID(ctx context.Context, id, ip string) context.Context {
	ctx = context.WithValue(ctx, keyRequestID, id)
	return context.WithValue(ctx, keyClientIP, ip)
}

// RequestID returns the request id of ctx.
func RequestID(ctx context.Context) string { s, _ := ctx.Value(keyRequestID).(string); return s }

// ClientIP returns the client IP stored in ctx.
func ClientIP(ctx context.Context) string { s, _ := ctx.Value(keyClientIP).(string); return s }

// WriteJSON writes v with status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// Resolve converts err to an *apierr.Error, logging internal errors.
func Resolve(r *http.Request, log *slog.Logger, err error) *apierr.Error {
	e, ok := apierr.As(err)
	if !ok && log != nil {
		log.Error("internal error", "request_id", RequestID(r.Context()), "method", r.Method, "path", r.URL.Path, "err", err)
	}
	return e
}

// WriteError writes the native envelope {error, code, request_id, details}.
func WriteError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	e := Resolve(r, log, err)
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	if e.Code == apierr.Unauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="modelbox"`)
	}
	body := map[string]any{"error": e.Message, "code": e.Code, "request_id": RequestID(r.Context())}
	if len(e.Details) > 0 {
		body["details"] = e.Details
	}
	WriteJSON(w, e.Code.Status(), body)
}

// OpenAIType maps codes to OpenAI error types.
func OpenAIType(c apierr.Code) string {
	switch c {
	case apierr.Unauthorized:
		return "authentication_error"
	case apierr.Forbidden:
		return "permission_error"
	case apierr.RateLimited:
		return "rate_limit_error"
	case apierr.NotFound, apierr.Validation, apierr.InvalidOption, apierr.PayloadTooLarge, apierr.UnsupportedMediaType, apierr.Conflict:
		return "invalid_request_error"
	}
	return "server_error"
}

// OpenAIErrorBody builds the OpenAI error envelope.
func OpenAIErrorBody(e *apierr.Error) map[string]any {
	var param any
	if e.Details != nil {
		if o, ok := e.Details["option"]; ok {
			param = o
		}
	}
	return map[string]any{"error": map[string]any{"message": e.Message, "type": OpenAIType(e.Code), "param": param, "code": string(e.Code)}}
}

// WriteOpenAIError writes the OpenAI envelope.
func WriteOpenAIError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	e := Resolve(r, log, err)
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	if e.Code == apierr.Unauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="modelbox"`)
	}
	WriteJSON(w, e.Code.Status(), OpenAIErrorBody(e))
}

// Body read deadlines (L2). http.Server.ReadTimeout cannot be used because
// responses stream for minutes, so the deadline only covers reading the
// request body and is lifted as soon as the body is consumed.
const (
	ManagementBodyTimeout = 30 * time.Second
	InferenceBodyTimeout  = 2 * time.Minute
	UploadBodyTimeout     = 10 * time.Minute
)

// BodyDeadline limits how long reading r's body may take: a client that
// trickles its body is cut off after d. The deadline is cleared when the body
// returns EOF or an error, or is closed, so streaming responses and slow
// handlers are not affected. Requests without a body are left alone. Calling
// it again on the same request moves the deadline (handlers extend the
// global default set before routing).
func BodyDeadline(w http.ResponseWriter, r *http.Request, d time.Duration) {
	if r.Body == nil || r.Body == http.NoBody || (r.ContentLength == 0 && len(r.TransferEncoding) == 0) {
		return
	}
	if db, ok := r.Body.(*deadlineBody); ok {
		// Already limited (e.g. the global default): move the deadline.
		if !db.done {
			_ = db.rc.SetReadDeadline(time.Now().Add(d))
		}
		return
	}
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(d)) != nil {
		return // not supported (e.g. some test recorders)
	}
	r.Body = &deadlineBody{ReadCloser: r.Body, rc: rc}
}

// DrainBody reads and discards up to max bytes of r's body before an early
// error response (e.g. 429). Otherwise the server closes the connection while
// the client is still sending a large body, and the client or a proxy in
// between reports a connection error instead of the status code. The body
// deadline still applies.
func DrainBody(r *http.Request, max int64) {
	if r.Body != nil {
		_, _ = io.CopyN(io.Discard, r.Body, max)
	}
}

type deadlineBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	done bool
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.clear()
	}
	return n, err
}

func (b *deadlineBody) Close() error {
	b.clear()
	return b.ReadCloser.Close()
}

func (b *deadlineBody) clear() {
	if !b.done {
		b.done = true
		_ = b.rc.SetReadDeadline(time.Time{})
	}
}

// DecodeJSON decodes a JSON request body (limit bytes, unknown fields
// allowed only if lenient) into v.
func DecodeJSON(w http.ResponseWriter, r *http.Request, limit int64, v any, strict bool) error {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || (mt != "application/json" && !strings.HasSuffix(mt, "+json")) {
			return apierr.New(apierr.UnsupportedMediaType, "Content-Type must be application/json")
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return apierr.New(apierr.PayloadTooLarge, "request body exceeds %d bytes", limit)
		}
		if errors.Is(err, io.EOF) {
			return apierr.New(apierr.Validation, "request body is empty")
		}
		return apierr.New(apierr.Validation, "invalid JSON: %s", trimErr(err))
	}
	if dec.More() {
		return apierr.New(apierr.Validation, "invalid JSON: trailing data")
	}
	return nil
}

func trimErr(err error) string {
	s := err.Error()
	s = strings.TrimPrefix(s, "json: ")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// Errorf is a shorthand for validation errors.
func Errorf(format string, args ...any) error { return apierr.New(apierr.Validation, format, args...) }

var _ = fmt.Sprintf
