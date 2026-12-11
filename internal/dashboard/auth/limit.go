package auth

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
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

// LoginLimiter limits failed logins per client network and per account.
// Only failures consume budget; a success resets the account counter.
//
// IPv6 clients are grouped by /64 (one subscriber usually controls a whole
// /64). Client and account failures live in separate tables, each bounded
// (MaxEntries); when a table is full, entries whose window has expired go
// first, then the oldest entries that are not currently locked out, and only
// then the oldest lockouts. So flooding the limiter with fresh addresses or
// e-mail addresses cannot wipe an active lockout (L1).
type LoginLimiter struct {
	mu   sync.Mutex
	ips  failureTable
	accs failureTable
	now  func() time.Time
	// PerIP failures allowed in Window per client network, PerAccount per
	// account.
	PerIP, PerAccount int
	Window            time.Duration
	// MaxEntries bounds each table (clients, accounts).
	MaxEntries int
}

type failureTable map[string][]time.Time

// NewLoginLimiter returns a limiter allowing 10 failures per client network
// and 5 per account within 15 minutes, with at most 50,000 tracked clients
// and 50,000 tracked accounts.
func NewLoginLimiter() *LoginLimiter {
	return &LoginLimiter{ips: failureTable{}, accs: failureTable{}, now: time.Now, PerIP: 10, PerAccount: 5,
		Window: 15 * time.Minute, MaxEntries: 50000}
}

// ClientKey returns the rate limiting key of a client address: the address
// itself for IPv4, its /64 network for IPv6. Unparsable input is used as is.
func ClientKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String()
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return a.String()
	}
	return p.String()
}

func accountKey(account string) string { return strings.ToLower(strings.TrimSpace(account)) }

// Check reports whether a login attempt is allowed and otherwise the time
// until it is.
func (l *LoginLimiter) Check(ip, account string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if w := l.blocked(l.ips, ClientKey(ip), l.PerIP, now); w > 0 {
		return false, w
	}
	if w := l.blocked(l.accs, accountKey(account), l.PerAccount, now); w > 0 {
		return false, w
	}
	return true, 0
}

func (l *LoginLimiter) blocked(t failureTable, key string, max int, now time.Time) time.Duration {
	ts := l.prune(t, key, now)
	if len(ts) < max {
		return 0
	}
	return ts[len(ts)-max].Add(l.Window).Sub(now)
}

func (l *LoginLimiter) prune(t failureTable, key string, now time.Time) []time.Time {
	ts := t[key]
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= l.Window {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(t, key)
	} else {
		t[key] = ts
	}
	return ts
}

// Fail records a failed attempt.
func (l *LoginLimiter) Fail(ip, account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.record(l.ips, ClientKey(ip), l.PerIP, now)
	l.record(l.accs, accountKey(account), l.PerAccount, now)
}

func (l *LoginLimiter) record(t failureTable, key string, max int, now time.Time) {
	ts := l.prune(t, key, now)
	if len(ts) == 0 && l.MaxEntries > 0 && len(t) >= l.MaxEntries {
		l.evict(t, max, now)
	}
	if len(ts) >= 2*max { // only the newest max entries matter
		ts = ts[len(ts)-max:]
	}
	t[key] = append(ts, now)
}

// evict frees about a tenth of a full table: expired entries, then the
// oldest unlocked ones, then (only if everything is locked) the oldest
// lockouts.
func (l *LoginLimiter) evict(t failureTable, max int, now time.Time) {
	target := len(t) - l.MaxEntries + l.MaxEntries/10 + 1
	type ent struct {
		key    string
		last   time.Time
		locked bool
	}
	var cands []ent
	for k := range t {
		ts := l.prune(t, k, now)
		if len(ts) == 0 {
			target--
			continue
		}
		cands = append(cands, ent{k, ts[len(ts)-1], len(ts) >= max})
	}
	if target <= 0 {
		return
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].locked != cands[j].locked {
			return !cands[i].locked
		}
		return cands[i].last.Before(cands[j].last)
	})
	for i := 0; i < target && i < len(cands); i++ {
		delete(t, cands[i].key)
	}
}

// Succeed clears the account's failures.
func (l *LoginLimiter) Succeed(account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.accs, accountKey(account))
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

// TrustedProxyWarnings describes risky MODELBOX_TRUSTED_PROXIES entries:
// IPv4 ranges wider than one address and IPv6 ranges wider than /128 also
// cover other hosts on that network, e.g. the Docker bridge gateway through
// which docker-proxy forwards published ports – their X-Forwarded-For would
// then be trusted (spoofable client IPs, M3).
func TrustedProxyWarnings(trusted []netip.Prefix) []string {
	var out []string
	for _, p := range trusted {
		if p.Bits() == p.Addr().BitLen() {
			continue
		}
		msg := "trusted proxy range " + p.String() + " covers more than one address; every host in it (e.g. a Docker bridge gateway"
		if p.Addr().Is4() && p.Bits() <= 24 {
			gw := p.Masked().Addr().Next()
			msg += " " + gw.String()
		}
		out = append(out, msg+") can spoof client IPs via X-Forwarded-For; trust only your reverse proxy's address (/32)")
	}
	return out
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
