// Package config loads the dashboard configuration. Configuration comes only
// from MODELBOX_* environment variables (documented in docs/API.md); runtime
// tunables live in the database (settings).
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the validated dashboard configuration.
type Config struct {
	Listen       string // MODELBOX_LISTEN, HTTP (UI, APIs)
	GRPCListen   string // MODELBOX_GRPC_LISTEN, node control plane
	DatabaseURL  string // MODELBOX_DATABASE_URL
	DataDir      string // MODELBOX_DATA_DIR (CA in <data>/pki)
	PublicURL    *url.URL
	PublicHosts  []string // SANs of the gRPC server certificate
	GRPCEndpoint string   // host:port nodes dial (shown in the UI)

	TrustedProxies []netip.Prefix

	AdminEmail    string
	AdminPassword string
	// AdminPasswordMustChange forces the bootstrap admin to change a password
	// given in MODELBOX_ADMIN_PASSWORD at first login
	// (MODELBOX_ADMIN_PASSWORD_MUST_CHANGE, default true). Generated
	// passwords always must be changed.
	AdminPasswordMustChange bool

	CatalogURLs []string

	LogLevel  string
	LogFormat string

	SessionIdle     time.Duration
	SessionAbsolute time.Duration
	CookieSecure    bool

	MaxBodyBytes          int64 // management JSON
	MaxInferenceBodyBytes int64 // inference JSON (images as base64)
	MaxUploadBytes        int64 // multipart uploads (audio, images)
	InferenceTimeout      time.Duration

	BootstrapEnrollToken     string // secret part (43 chars base64url)
	BootstrapEnrollTokenFile string // where the full token is written

	DBConnectTimeout time.Duration
}

// Load reads the environment via getenv (os.Getenv when nil).
func Load(getenv func(string) string) (*Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	var errs []error
	env := func(k, def string) string {
		if v := strings.TrimSpace(getenv("MODELBOX_" + k)); v != "" {
			return v
		}
		return def
	}
	dur := func(k string, def time.Duration) time.Duration {
		v := env(k, "")
		if v == "" {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("MODELBOX_%s: invalid duration %q", k, v))
			return def
		}
		return d
	}
	size := func(k string, def int64) int64 {
		v := env(k, "")
		if v == "" {
			return def
		}
		n, err := parseSize(v)
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Errorf("MODELBOX_%s: invalid size %q", k, v))
			return def
		}
		return n
	}

	c := &Config{
		Listen:                   env("LISTEN", ":8080"),
		GRPCListen:               env("GRPC_LISTEN", ":7443"),
		DatabaseURL:              env("DATABASE_URL", ""),
		DataDir:                  env("DATA_DIR", "/data"),
		AdminEmail:               env("ADMIN_EMAIL", "admin@localhost"),
		AdminPassword:            getenv("MODELBOX_ADMIN_PASSWORD"),
		LogLevel:                 strings.ToLower(env("LOG_LEVEL", "info")),
		LogFormat:                strings.ToLower(env("LOG_FORMAT", "text")),
		SessionIdle:              dur("SESSION_IDLE", 24*time.Hour),
		SessionAbsolute:          dur("SESSION_MAX_AGE", 14*24*time.Hour),
		MaxBodyBytes:             size("MAX_BODY_BYTES", 1<<20),
		MaxInferenceBodyBytes:    size("MAX_INFERENCE_BODY_BYTES", 16<<20),
		MaxUploadBytes:           size("MAX_UPLOAD_BYTES", 100<<20),
		InferenceTimeout:         dur("INFERENCE_TIMEOUT", 10*time.Minute),
		BootstrapEnrollToken:     strings.TrimSpace(getenv("MODELBOX_BOOTSTRAP_ENROLL_TOKEN")),
		BootstrapEnrollTokenFile: env("BOOTSTRAP_ENROLL_TOKEN_FILE", ""),
		DBConnectTimeout:         dur("DB_CONNECT_TIMEOUT", 60*time.Second),
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("MODELBOX_DATABASE_URL is required"))
	}
	switch v := strings.ToLower(env("ADMIN_PASSWORD_MUST_CHANGE", "true")); v {
	case "true", "1", "yes":
		c.AdminPasswordMustChange = true
	case "false", "0", "no":
	default:
		errs = append(errs, fmt.Errorf("MODELBOX_ADMIN_PASSWORD_MUST_CHANGE: want true or false, got %q", v))
	}
	pu, err := url.Parse(env("PUBLIC_URL", "http://localhost:8080"))
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" || pu.User != nil {
		errs = append(errs, fmt.Errorf("MODELBOX_PUBLIC_URL: must be an absolute http(s) URL"))
		pu, _ = url.Parse("http://localhost:8080")
	}
	pu.Path = strings.TrimRight(pu.Path, "/")
	pu.RawQuery, pu.Fragment = "", ""
	c.PublicURL = pu

	for _, h := range splitList(env("PUBLIC_HOSTS", "")) {
		c.PublicHosts = append(c.PublicHosts, h)
	}
	if pu.Hostname() != "" {
		c.PublicHosts = append(c.PublicHosts, pu.Hostname())
	}
	c.GRPCEndpoint = env("GRPC_ENDPOINT", net.JoinHostPort(pu.Hostname(), portOf(c.GRPCListen, "7443")))
	if h, _, err := net.SplitHostPort(c.GRPCEndpoint); err == nil && h != "" {
		c.PublicHosts = append(c.PublicHosts, h)
	}
	c.PublicHosts = dedupe(c.PublicHosts)

	for _, p := range splitList(env("TRUSTED_PROXIES", "")) {
		pr, err := parsePrefix(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("MODELBOX_TRUSTED_PROXIES: %v", err))
			continue
		}
		c.TrustedProxies = append(c.TrustedProxies, pr)
	}
	for _, u := range splitList(env("CATALOG_URLS", "")) {
		pu, err := url.Parse(u)
		if err != nil || pu.Scheme != "https" || pu.Host == "" || pu.User != nil {
			errs = append(errs, fmt.Errorf("MODELBOX_CATALOG_URLS: %q is not an https URL", u))
			continue
		}
		c.CatalogURLs = append(c.CatalogURLs, u)
	}
	switch v := env("COOKIE_SECURE", "auto"); v {
	case "auto":
		c.CookieSecure = pu.Scheme == "https"
	case "true", "1":
		c.CookieSecure = true
	case "false", "0":
		c.CookieSecure = false
	default:
		errs = append(errs, fmt.Errorf("MODELBOX_COOKIE_SECURE: want auto|true|false, got %q", v))
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("MODELBOX_LOG_LEVEL: want debug|info|warn|error"))
	}
	switch c.LogFormat {
	case "text", "json":
	default:
		errs = append(errs, fmt.Errorf("MODELBOX_LOG_FORMAT: want text|json"))
	}
	if c.AdminPassword != "" && len(c.AdminPassword) < 12 {
		errs = append(errs, errors.New("MODELBOX_ADMIN_PASSWORD: must be at least 12 characters"))
	}
	if c.SessionAbsolute < c.SessionIdle {
		errs = append(errs, errors.New("MODELBOX_SESSION_MAX_AGE must be >= MODELBOX_SESSION_IDLE"))
	}
	return c, errors.Join(errs...)
}

// Origin returns the scheme://host of the public URL (for Origin checks).
func (c *Config) Origin() string { return c.PublicURL.Scheme + "://" + c.PublicURL.Host }

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		k := strings.ToLower(s)
		if s == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out
}

func portOf(listen, def string) string {
	if _, p, err := net.SplitHostPort(listen); err == nil && p != "" {
		return p
	}
	return def
}

func parsePrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), nil
}

// parseSize parses "1048576", "64M", "1G", "512K" (binary units).
func parseSize(s string) (int64, error) {
	s = strings.TrimSuffix(strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(s)), "B"), "I")
	mult := int64(1)
	if n := len(s); n > 0 {
		switch s[n-1] {
		case 'K':
			mult, s = 1<<10, s[:n-1]
		case 'M':
			mult, s = 1<<20, s[:n-1]
		case 'G':
			mult, s = 1<<30, s[:n-1]
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	return v * mult, nil
}
