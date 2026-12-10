package auth

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- rate limiting

// Limiter is an in-memory token bucket limiter keyed by string. Buckets idle
// for longer than a full refill are garbage collected. (Single-instance
// assumption: limits are per dashboard process; documented.)
type Limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	now     func() time.Time
	lastGC  time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
	rate   float64 // tokens per second
	burst  float64
}

// NewLimiter returns an empty limiter.
func NewLimiter() *Limiter { return &Limiter{buckets: map[string]*bucket{}, now: time.Now} }

// Allow takes one token from the bucket key with the given capacity (burst)
// refilled at perMinute/60 tokens per second. It returns whether the request
// is allowed and, if not, how long until a token is available. perMinute <= 0
// means unlimited.
func (l *Limiter) Allow(key string, perMinute int, burst int) (bool, time.Duration) {
	if perMinute <= 0 {
		return true, 0
	}
	if burst <= 0 {
		burst = perMinute
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.gc(now)
	b := l.buckets[key]
	rate := float64(perMinute) / 60
	if b == nil || b.rate != rate || b.burst != float64(burst) {
		b = &bucket{tokens: float64(burst), last: now, rate: rate, burst: float64(burst)}
		l.buckets[key] = b
	}
	b.tokens = math.Min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
	return false, wait
}

func (l *Limiter) gc(now time.Time) {
	if now.Sub(l.lastGC) < time.Minute {
		return
	}
	l.lastGC = now
	for k, b := range l.buckets {
		if now.Sub(b.last).Seconds()*b.rate >= b.burst {
			delete(l.buckets, k)
		}
	}
}

// LoginLimiter limits failed logins per client IP and per account. Only
// failures consume budget; a success resets the account counter.
type LoginLimiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	now      func() time.Time
	// PerIP failures allowed in Window per IP, PerAccount per account.
	PerIP, PerAccount int
	Window            time.Duration
}

// NewLoginLimiter returns a limiter allowing 10 failures per IP and 5 per
// account within 15 minutes.
func NewLoginLimiter() *LoginLimiter {
	return &LoginLimiter{failures: map[string][]time.Time{}, now: time.Now, PerIP: 10, PerAccount: 5, Window: 15 * time.Minute}
}

// Check reports whether a login attempt is allowed and otherwise the time
// until it is.
func (l *LoginLimiter) Check(ip, account string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if w := l.blocked("ip:"+ip, l.PerIP, now); w > 0 {
		return false, w
	}
	if w := l.blocked("acct:"+strings.ToLower(account), l.PerAccount, now); w > 0 {
		return false, w
	}
	return true, 0
}

func (l *LoginLimiter) blocked(key string, max int, now time.Time) time.Duration {
	ts := l.prune(key, now)
	if len(ts) < max {
		return 0
	}
	return ts[len(ts)-max].Add(l.Window).Sub(now)
}

func (l *LoginLimiter) prune(key string, now time.Time) []time.Time {
	ts := l.failures[key]
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= l.Window {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.failures, key)
	} else {
		l.failures[key] = ts
	}
	return ts
}

// Fail records a failed attempt.
func (l *LoginLimiter) Fail(ip, account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, k := range []string{"ip:" + ip, "acct:" + strings.ToLower(account)} {
		ts := l.prune(k, now)
		if len(ts) > 100 {
			ts = ts[len(ts)-100:]
		}
		l.failures[k] = append(ts, now)
	}
	if len(l.failures) > 100000 { // memory bound under attack
		l.failures = map[string][]time.Time{}
	}
}

// Succeed clears the account's failures.
func (l *LoginLimiter) Succeed(account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, "acct:"+strings.ToLower(account))
}

// ---------------------------------------------------------------- client IP

// ClientIP extracts the client address. X-Forwarded-For is honoured only when
// the direct peer is a trusted proxy; it is walked from the right, skipping
// trusted proxies, so clients cannot spoof their address by prepending values.
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	peer := remoteAddr(r.RemoteAddr)
	if !peer.IsValid() {
		return r.RemoteAddr
	}
	if !isTrusted(peer, trusted) {
		return peer.String()
	}
	hops := r.Header.Values("X-Forwarded-For")
	var all []string
	for _, h := range hops {
		for _, p := range strings.Split(h, ",") {
			all = append(all, strings.TrimSpace(p))
		}
	}
	for i := len(all) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(all[i])
		if err != nil {
			break
		}
		a = a.Unmap()
		if !isTrusted(a, trusted) {
			return a.String()
		}
	}
	return peer.String()
}

func remoteAddr(s string) netip.Addr {
	host, _, err := net.SplitHostPort(s)
	if err != nil {
		host = s
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- CSRF

// CSRFHeader is the header cookie-authenticated unsafe requests must carry.
const CSRFHeader = "X-Modelbox-CSRF"

// SafeMethod reports whether m does not change state.
func SafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// CheckCSRF validates a cookie-authenticated request: unsafe methods need
// X-Modelbox-CSRF: 1 (a non-simple header forcing a CORS preflight) and an
// Origin (or, if absent, Referer) equal to the public origin. Returns "" when
// the request passes, otherwise the reason.
func CheckCSRF(r *http.Request, publicOrigin string) string {
	if SafeMethod(r.Method) {
		return ""
	}
	if r.Header.Get(CSRFHeader) != "1" {
		return "missing " + CSRFHeader + " header"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		ref := r.Header.Get("Referer")
		if ref == "" {
			return "missing Origin header"
		}
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" {
			return "invalid Referer"
		}
		origin = u.Scheme + "://" + u.Host
	}
	if !strings.EqualFold(origin, publicOrigin) {
		return "cross-origin request"
	}
	return ""
}
