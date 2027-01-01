// Package node implements the modelbox node agent: configuration,
// enrollment, the control stream client, the reconciler that makes the
// drivers match the dashboard's desired deployments, state persistence, and
// the mTLS inference proxy the dashboard calls.
package node

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

// EnvPrefix is the prefix of environment variables overriding node.yaml.
const EnvPrefix = "MODELBOX_NODE_"

// Config defaults.
const (
	DefaultDataDir        = "/data"
	DefaultListen         = ":7444"
	DefaultHealthListen   = "127.0.0.1:7445"
	DefaultMaxBodySize    = 64 << 20
	DefaultRequestTimeout = 30 * time.Minute
	DefaultDashboardPort  = "7443"
)

// Config is the content of node.yaml (strict: unknown fields are errors).
//
// Every scalar can be overridden by an environment variable, see
// ApplyEnv. Sizes accept binary units ("16G", "512M"), durations Go
// syntax ("30m").
type Config struct {
	// Dashboard is the control endpoint "host:port" (port defaults to 7443).
	Dashboard string `yaml:"dashboard"`
	// EnrollToken is only needed for the first start (or to re-enroll).
	EnrollToken string `yaml:"enroll_token"`
	// DataDir holds credentials (pki/) and state.json.
	DataDir string `yaml:"data_dir"`
	// Listen is the inference (mTLS) listen address.
	Listen string `yaml:"listen"`
	// AdvertiseURL is how the dashboard reaches the inference endpoint,
	// e.g. "https://10.0.0.5:7444". Default: first non-loopback IP + listen port.
	AdvertiseURL string `yaml:"advertise_url"`
	// HealthListen serves GET /healthz without TLS; keep it on loopback.
	HealthListen string `yaml:"health_listen"`
	// MaxBodySize limits proxied request bodies.
	MaxBodySize catalog.Size `yaml:"max_body_size"`
	// RequestTimeout bounds one proxied inference request.
	RequestTimeout time.Duration `yaml:"request_timeout"`
	// DiskPath is the directory whose file system is reported as model
	// disk (default: data_dir). Point it at the models volume if it is on
	// a different file system.
	DiskPath string `yaml:"disk_path"`
	// Limits are hard ceilings reported to the dashboard; admins can only
	// set effective limits below them.
	Limits LimitsConfig `yaml:"limits"`
	// Drivers enables drivers by name with their driver-specific config.
	Drivers map[string]yaml.Node `yaml:"drivers"`
}

// LimitsConfig are the node.yaml hard ceilings (0 = no ceiling).
type LimitsConfig struct {
	RAM             catalog.Size `yaml:"ram"`
	VRAM            catalog.Size `yaml:"vram"`
	Disk            catalog.Size `yaml:"disk"`
	CPUThreads      int32        `yaml:"cpu_threads"`
	MaxLoadedModels int32        `yaml:"max_loaded_models"`
	NumParallel     int32        `yaml:"num_parallel"`
}

// Proto converts the ceilings to the wire type.
func (l LimitsConfig) Proto() *modelboxv1.Limits {
	return &modelboxv1.Limits{
		MaxRamBytes:     l.RAM.Bytes(),
		MaxVramBytes:    l.VRAM.Bytes(),
		MaxDiskBytes:    l.Disk.Bytes(),
		MaxLoadedModels: l.MaxLoadedModels,
		NumParallel:     l.NumParallel,
		CpuThreads:      l.CPUThreads,
	}
}

// LoadConfig reads path (strict YAML), applies environment overrides from
// environ (os.Environ() format) and defaults, and validates the result.
// If path is empty or does not exist and allowMissing is true, the config
// comes from the environment alone.
func LoadConfig(path string, allowMissing bool, environ []string) (*Config, error) {
	var c Config
	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := decodeStrict(data, &c); err != nil {
				return nil, fmt.Errorf("config %s: %w", path, err)
			}
		case errors.Is(err, os.ErrNotExist) && allowMissing:
		default:
			return nil, fmt.Errorf("config: %w", err)
		}
	}
	if err := c.ApplyEnv(environ); err != nil {
		return nil, err
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// ParseConfig decodes YAML strictly without env overrides and validates it
// (defaults applied). Useful for tests and config checks.
func ParseConfig(data []byte) (*Config, error) {
	var c Config
	if err := decodeStrict(data, &c); err != nil {
		return nil, err
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func decodeStrict(data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("multiple YAML documents are not allowed")
	}
	return nil
}

// ApplyEnv applies MODELBOX_NODE_* overrides:
//
//	DASHBOARD, ENROLL_TOKEN, ENROLL_TOKEN_FILE, DATA_DIR, LISTEN,
//	ADVERTISE_URL, HEALTH_LISTEN, MAX_BODY_SIZE, REQUEST_TIMEOUT, DISK_PATH,
//	LIMITS_RAM, LIMITS_VRAM, LIMITS_DISK, LIMITS_CPU_THREADS,
//	LIMITS_MAX_LOADED_MODELS, LIMITS_NUM_PARALLEL,
//	DRIVERS (comma list; enables drivers missing from node.yaml with defaults),
//	<DRIVER>_URL (e.g. OLLAMA_URL, WHISPERCPP_URL), WHISPERCPP_MODELS_DIR,
//	SDCPP_MODELS_DIR.
func (c *Config) ApplyEnv(environ []string) error {
	env := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, EnvPrefix) {
			env[strings.TrimPrefix(k, EnvPrefix)] = v
		}
	}
	str := func(key string, dst *string) {
		if v, ok := env[key]; ok {
			*dst = strings.TrimSpace(v)
		}
	}
	size := func(key string, dst *catalog.Size) error {
		if v, ok := env[key]; ok {
			s, err := catalog.ParseSize(strings.TrimSpace(v))
			if err != nil {
				return fmt.Errorf("%s%s: %w", EnvPrefix, key, err)
			}
			*dst = s
		}
		return nil
	}
	i32 := func(key string, dst *int32) error {
		if v, ok := env[key]; ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 32)
			if err != nil {
				return fmt.Errorf("%s%s: %w", EnvPrefix, key, err)
			}
			*dst = int32(n)
		}
		return nil
	}
	str("DASHBOARD", &c.Dashboard)
	str("ENROLL_TOKEN", &c.EnrollToken)
	if p, ok := env["ENROLL_TOKEN_FILE"]; ok && p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("%sENROLL_TOKEN_FILE: %w", EnvPrefix, err)
		}
		c.EnrollToken = strings.TrimSpace(string(b))
	}
	str("DATA_DIR", &c.DataDir)
	str("LISTEN", &c.Listen)
	str("ADVERTISE_URL", &c.AdvertiseURL)
	str("HEALTH_LISTEN", &c.HealthListen)
	str("DISK_PATH", &c.DiskPath)
	if v, ok := env["REQUEST_TIMEOUT"]; ok {
		d, err := time.ParseDuration(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("%sREQUEST_TIMEOUT: %w", EnvPrefix, err)
		}
		c.RequestTimeout = d
	}
	for _, e := range []error{
		size("MAX_BODY_SIZE", &c.MaxBodySize),
		size("LIMITS_RAM", &c.Limits.RAM),
		size("LIMITS_VRAM", &c.Limits.VRAM),
		size("LIMITS_DISK", &c.Limits.Disk),
		i32("LIMITS_CPU_THREADS", &c.Limits.CPUThreads),
		i32("LIMITS_MAX_LOADED_MODELS", &c.Limits.MaxLoadedModels),
		i32("LIMITS_NUM_PARALLEL", &c.Limits.NumParallel),
	} {
		if e != nil {
			return e
		}
	}
	if v, ok := env["DRIVERS"]; ok {
		for _, name := range strings.Split(v, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if c.Drivers == nil {
				c.Drivers = map[string]yaml.Node{}
			}
			if _, ok := c.Drivers[name]; !ok {
				c.Drivers[name] = yaml.Node{}
			}
		}
	}
	for name := range c.Drivers {
		up := strings.ToUpper(name)
		for _, field := range []string{"url", "models_dir"} {
			if v, ok := env[up+"_"+strings.ToUpper(field)]; ok {
				n := c.Drivers[name]
				setMappingValue(&n, field, strings.TrimSpace(v))
				c.Drivers[name] = n
			}
		}
	}
	return nil
}

// setMappingValue sets key to a string value in a YAML mapping node,
// turning an empty/null node into a mapping.
func setMappingValue(n *yaml.Node, key, value string) {
	if n.Kind != yaml.MappingNode {
		*n = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
			return
		}
	}
	n.Content = append(n.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
}

func (c *Config) applyDefaults() {
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir
	}
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.HealthListen == "" {
		c.HealthListen = DefaultHealthListen
	}
	if c.MaxBodySize == 0 {
		c.MaxBodySize = DefaultMaxBodySize
	}
	if c.RequestTimeout == 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	if c.DiskPath == "" {
		c.DiskPath = c.DataDir
	}
	if c.Dashboard != "" {
		if _, _, err := net.SplitHostPort(c.Dashboard); err != nil {
			c.Dashboard = net.JoinHostPort(strings.Trim(c.Dashboard, "[]"), DefaultDashboardPort)
		}
	}
}

// Validate checks the config. It does not resolve the default advertise
// URL (see ResolveAdvertiseURL).
func (c *Config) Validate() error {
	var problems []string
	add := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }
	if c.Dashboard == "" {
		add("dashboard is required (host:7443)")
	} else if h, p, err := net.SplitHostPort(c.Dashboard); err != nil || h == "" || p == "" {
		add("dashboard %q must be host:port", c.Dashboard)
	} else if strings.Contains(c.Dashboard, "/") {
		add("dashboard %q must be host:port without scheme", c.Dashboard)
	}
	if !strings.HasPrefix(c.DataDir, "/") {
		add("data_dir must be an absolute path")
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		add("listen %q: %v", c.Listen, err)
	}
	if _, _, err := net.SplitHostPort(c.HealthListen); err != nil {
		add("health_listen %q: %v", c.HealthListen, err)
	}
	if c.AdvertiseURL != "" {
		if err := checkAdvertiseURL(c.AdvertiseURL); err != nil {
			add("advertise_url: %v", err)
		}
	}
	if c.MaxBodySize < 0 {
		add("max_body_size must be positive")
	}
	if c.RequestTimeout < 0 {
		add("request_timeout must be positive")
	}
	l := c.Limits
	if l.RAM < 0 || l.VRAM < 0 || l.Disk < 0 || l.CPUThreads < 0 || l.MaxLoadedModels < 0 || l.NumParallel < 0 {
		add("limits must not be negative")
	}
	if len(c.Drivers) == 0 {
		add("no drivers configured (drivers: {ollama: {...}, whispercpp: {...}, sdcpp: {...}, rembg: {...}})")
	}
	for _, name := range c.DriverNames() {
		if _, ok := drivers.Get(name); !ok {
			add("unknown driver %q (known: %v)", name, drivers.Names())
		}
	}
	if c.EnrollToken != "" && !strings.HasPrefix(strings.TrimSpace(c.EnrollToken), "mbx1.") {
		add("enroll_token must start with mbx1.")
	}
	if len(problems) > 0 {
		return fmt.Errorf("config: %s", strings.Join(problems, "; "))
	}
	return nil
}

func checkAdvertiseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "https" || u.Hostname() == "" {
		return fmt.Errorf("%q must be https://host[:port]", raw)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%q must not contain a path, query, fragment or credentials", raw)
	}
	return nil
}

// DriverNames returns the configured driver names, sorted.
func (c *Config) DriverNames() []string {
	out := make([]string, 0, len(c.Drivers))
	for n := range c.Drivers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ResolveAdvertiseURL returns AdvertiseURL or, if empty, https://<first
// non-loopback unicast IP>:<listen port>.
func (c *Config) ResolveAdvertiseURL() (string, error) {
	if c.AdvertiseURL != "" {
		return strings.TrimRight(c.AdvertiseURL, "/"), nil
	}
	_, port, _ := net.SplitHostPort(c.Listen)
	ip, err := detectIP()
	if err != nil {
		return "", fmt.Errorf("cannot detect advertise address (set advertise_url): %w", err)
	}
	return "https://" + net.JoinHostPort(ip, port), nil
}

func detectIP() (string, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}
	var v6 string
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLoopback() || !ipn.IP.IsGlobalUnicast() {
			continue
		}
		if ipn.IP.To4() != nil {
			return ipn.IP.String(), nil
		}
		if v6 == "" {
			v6 = ipn.IP.String()
		}
	}
	if v6 != "" {
		return v6, nil
	}
	return "", errors.New("no non-loopback address")
}
