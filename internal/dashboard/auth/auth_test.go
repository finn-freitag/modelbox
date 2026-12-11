package auth

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestPasswordHash(t *testing.T) {
	ctx := context.Background()
	h, err := HashPassword(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected hash format %q", h)
	}
	if !CheckPassword(ctx, h, "correct horse battery") {
		t.Error("correct password rejected")
	}
	if CheckPassword(ctx, h, "correct horse batterY") {
		t.Error("wrong password accepted")
	}
	if CheckPassword(ctx, "", "modelbox-dummy-password") {
		t.Error("empty hash (dummy) must never succeed")
	}
	if CheckPassword(ctx, "$2a$12$bcrypt", "x") {
		t.Error("garbage hash accepted")
	}
	h2, _ := HashPassword(ctx, "correct horse battery")
	if h == h2 {
		t.Error("salt not random")
	}
	if ValidatePassword("short") == nil || ValidatePassword(strings.Repeat("a", 12)) != nil {
		t.Error("password policy wrong")
	}
}

func TestAPIKeyFormat(t *testing.T) {
	k, prefix, hash, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(k) != 47 || !strings.HasPrefix(k, "mbx_") || !strings.HasPrefix(k, prefix) || len(prefix) != 12 {
		t.Fatalf("bad key %q prefix %q", k, prefix)
	}
	h, err := ParseAPIKey(k)
	if err != nil || h != hash {
		t.Fatalf("parse: %v", err)
	}
	for _, bad := range []string{"", "mbx_", k[:46], k + "a", "xbx_" + k[4:], k[:10] + "-" + k[11:]} {
		if _, err := ParseAPIKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	tok, th, err := NewSessionToken()
	if err != nil || len(tok) != 43 || len(th) != 64 {
		t.Fatal("session token")
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter()
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("k", 60, 3); !ok {
			t.Fatalf("request %d denied", i)
		}
	}
	ok, wait := l.Allow("k", 60, 3)
	if ok || wait <= 0 || wait > time.Second {
		t.Fatalf("4th request: ok=%v wait=%v", ok, wait)
	}
	if ok, _ := l.Allow("other", 60, 3); !ok {
		t.Error("buckets not independent")
	}
	now = now.Add(time.Second)
	if ok, _ := l.Allow("k", 60, 3); !ok {
		t.Error("not refilled after 1s at 1/s")
	}
	if ok, _ := l.Allow("k", 0, 0); !ok {
		t.Error("0 = unlimited")
	}
	now = now.Add(time.Hour)
	l.Allow("x", 60, 3)
	if len(l.buckets) != 1 {
		t.Errorf("gc left %d buckets", len(l.buckets))
	}
}

func TestLoginLimiter(t *testing.T) {
	l := NewLoginLimiter()
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		if ok, _ := l.Check("1.2.3.4", "a@x"); !ok {
			t.Fatal("blocked too early")
		}
		l.Fail("1.2.3.4", "A@x")
	}
	if ok, wait := l.Check("9.9.9.9", "a@X"); ok || wait <= 0 {
		t.Error("account limit not enforced across IPs (case-insensitive)")
	}
	if ok, _ := l.Check("1.2.3.4", "b@x"); !ok {
		t.Error("IP should still have budget for other accounts")
	}
	for i := 0; i < 5; i++ {
		l.Fail("1.2.3.4", "c@x")
	}
	if ok, _ := l.Check("1.2.3.4", "new@x"); ok {
		t.Error("IP limit not enforced")
	}
	now = now.Add(16 * time.Minute)
	if ok, _ := l.Check("1.2.3.4", "a@x"); !ok {
		t.Error("window did not expire")
	}
	l.Fail("5.5.5.5", "d@x")
	l.Succeed("d@x")
	if len(l.accs["d@x"]) != 0 {
		t.Error("success must reset account counter")
	}
}

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	cases := []struct {
		remote, xff, want string
	}{
		{"203.0.113.5:1234", "", "203.0.113.5"},
		{"203.0.113.5:1234", "1.1.1.1", "203.0.113.5"},             // untrusted peer: XFF ignored
		{"10.0.0.2:1234", "198.51.100.7", "198.51.100.7"},          // trusted proxy
		{"10.0.0.2:1234", "6.6.6.6, 198.51.100.7", "198.51.100.7"}, // spoofed left entry ignored
		{"10.0.0.2:1234", "198.51.100.7, 10.0.0.9", "198.51.100.7"},
		{"10.0.0.2:1234", "garbage", "10.0.0.2"},
		{"[::ffff:10.0.0.2]:1", "198.51.100.8", "198.51.100.8"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := ClientIP(r, trusted); got != c.want {
			t.Errorf("remote %s xff %q: got %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestCSRF(t *testing.T) {
	const origin = "https://mbx.example.com"
	cases := []struct {
		name, method, header, origin, referer string
		ok                                    bool
	}{
		{"get needs nothing", "GET", "", "", "", true},
		{"post ok", "POST", "1", origin, "", true},
		{"origin case-insensitive", "DELETE", "1", "https://MBX.example.com", "", true},
		{"missing header", "POST", "", origin, "", false},
		{"wrong header value", "POST", "true", origin, "", false},
		{"cross origin", "POST", "1", "https://evil.example", "", false},
		{"other port", "PATCH", "1", "https://mbx.example.com:8443", "", false},
		{"http scheme", "PUT", "1", "http://mbx.example.com", "", false},
		{"no origin, referer ok", "POST", "1", "", origin + "/deployments", true},
		{"no origin, bad referer", "POST", "1", "", "https://evil.example/x", false},
		{"no origin no referer", "POST", "1", "", "", false},
		{"null origin", "POST", "1", "null", "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, "/api/v1/x", nil)
		if c.header != "" {
			r.Header.Set(CSRFHeader, c.header)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.referer != "" {
			r.Header.Set("Referer", c.referer)
		}
		if got := CheckCSRF(r, origin) == ""; got != c.ok {
			t.Errorf("%s: ok=%v want %v (%s)", c.name, got, c.ok, CheckCSRF(r, origin))
		}
	}
}

// L1 (regression for the auditor's TestPoCLoginLimiterWipe): flooding the
// limiter with fresh addresses and e-mails must not clear an account lockout.
func TestLoginLimiterFloodKeepsLockout(t *testing.T) {
	l := NewLoginLimiter()
	l.MaxEntries = 5000
	for i := 0; i < 5; i++ {
		l.Fail("198.51.100.7", "admin@example.com")
	}
	if ok, _ := l.Check("198.51.100.8", "admin@example.com"); ok {
		t.Fatal("precondition: account should be locked")
	}
	for i := 0; i < 50001; i++ {
		l.Fail(fmt.Sprintf("2001:db8:%x::1", i), fmt.Sprintf("x%d@e", i))
	}
	if ok, _ := l.Check("198.51.100.8", "admin@example.com"); ok {
		t.Fatal("account lockout cleared by flooding the limiter")
	}
	if len(l.ips) > l.MaxEntries || len(l.accs) > l.MaxEntries {
		t.Fatalf("tables not bounded: %d ips, %d accounts", len(l.ips), len(l.accs))
	}
}

// L1: IPv6 clients are limited per /64.
func TestLoginLimiterIPv6Prefix(t *testing.T) {
	l := NewLoginLimiter()
	for i := 0; i < l.PerIP; i++ {
		l.Fail(fmt.Sprintf("2001:db8:1:2::%x", i+1), fmt.Sprintf("u%d@x", i))
	}
	if ok, _ := l.Check("2001:db8:1:2:ffff::9", "fresh@x"); ok {
		t.Fatal("other address in the same /64 not limited")
	}
	if ok, _ := l.Check("2001:db8:1:3::1", "fresh@x"); !ok {
		t.Fatal("neighbouring /64 limited")
	}
	if got := ClientKey("::ffff:192.0.2.1"); got != "192.0.2.1" {
		t.Fatalf("v4-mapped key %q", got)
	}
}

// M3 (regression for the auditor's TestPoCXFFSpoofViaGateway): with the
// compose default (only Caddy's fixed address is trusted) connections via the
// Docker bridge gateway cannot spoof their client IP, and broad trusted
// ranges are reported.
func TestXFFNotTrustedFromBridgeGateway(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("172.30.81.10/32")}
	r := httptest.NewRequest("POST", "/api/v1/auth/login", nil)
	r.RemoteAddr = "172.30.81.1:40000"
	r.Header.Set("X-Forwarded-For", "203.0.113.99")
	if got := ClientIP(r, trusted); got != "172.30.81.1" {
		t.Fatalf("gateway XFF honoured: %s", got)
	}
	r.RemoteAddr = "172.30.81.10:40000"
	if got := ClientIP(r, trusted); got != "203.0.113.99" {
		t.Fatalf("caddy XFF not honoured: %s", got)
	}
	if w := TrustedProxyWarnings(trusted); len(w) != 0 {
		t.Fatalf("warning for a /32: %v", w)
	}
	w := TrustedProxyWarnings([]netip.Prefix{netip.MustParsePrefix("172.30.81.0/24"), netip.MustParsePrefix("fd00::1/128")})
	if len(w) != 1 || !strings.Contains(w[0], "172.30.81.1") {
		t.Fatalf("warnings: %v", w)
	}
}
