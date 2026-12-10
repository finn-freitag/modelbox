// Package apierr defines the stable error codes of the dashboard APIs and their
// HTTP status mapping. Every handler error is converted to an *Error; anything
// that is not one is an internal error whose details are logged but never sent
// to clients.
package apierr

import (
	"errors"
	"fmt"
	"net/http"
)

// Code is a stable, documented error code (see docs/openapi.yaml).
type Code string

// Error codes.
const (
	Unauthorized         Code = "unauthorized"
	Forbidden            Code = "forbidden"
	CSRF                 Code = "csrf"
	NotFound             Code = "not_found"
	MethodNotAllowed     Code = "method_not_allowed"
	Validation           Code = "validation"
	InvalidOption        Code = "invalid_option"
	Conflict             Code = "conflict"
	PayloadTooLarge      Code = "payload_too_large"
	UnsupportedMediaType Code = "unsupported_media_type"
	RateLimited          Code = "rate_limited"
	NoCapacity           Code = "no_capacity"
	Unavailable          Code = "unavailable"
	UpstreamError        Code = "upstream_error"
	UpstreamTimeout      Code = "upstream_timeout"
	Internal             Code = "internal"
)

var statuses = map[Code]int{
	Unauthorized:         http.StatusUnauthorized,
	Forbidden:            http.StatusForbidden,
	CSRF:                 http.StatusForbidden,
	NotFound:             http.StatusNotFound,
	MethodNotAllowed:     http.StatusMethodNotAllowed,
	Validation:           http.StatusBadRequest,
	InvalidOption:        http.StatusBadRequest,
	Conflict:             http.StatusConflict,
	PayloadTooLarge:      http.StatusRequestEntityTooLarge,
	UnsupportedMediaType: http.StatusUnsupportedMediaType,
	RateLimited:          http.StatusTooManyRequests,
	NoCapacity:           http.StatusConflict,
	Unavailable:          http.StatusServiceUnavailable,
	UpstreamError:        http.StatusBadGateway,
	UpstreamTimeout:      http.StatusGatewayTimeout,
	Internal:             http.StatusInternalServerError,
}

// Status returns the HTTP status of a code (500 for unknown codes).
func (c Code) Status() int {
	if s, ok := statuses[c]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// Codes returns every defined code (for tests and docs).
func Codes() []Code {
	out := make([]Code, 0, len(statuses))
	for c := range statuses {
		out = append(out, c)
	}
	return out
}

// Error is an error with a stable code and a client-safe message.
type Error struct {
	Code    Code
	Message string
	// Details is optional structured information sent to the client.
	Details map[string]any
	// RetryAfter (seconds) is sent as Retry-After when > 0.
	RetryAfter int
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// New returns an *Error with a formatted message.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// WithDetails returns e with Details set.
func (e *Error) WithDetails(d map[string]any) *Error { e.Details = d; return e }

// Sentinel errors returned by the store; As maps them to codes.
var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
)

// As converts err to an *Error. Store sentinels map to not_found/conflict;
// anything else becomes an internal error (ok=false tells the caller to log it).
func As(err error) (e *Error, ok bool) {
	if errors.As(err, &e) {
		return e, true
	}
	switch {
	case errors.Is(err, ErrNotFound):
		return New(NotFound, "not found"), true
	case errors.Is(err, ErrConflict):
		return New(Conflict, "conflict with an existing object"), true
	}
	return New(Internal, "internal error"), false
}
