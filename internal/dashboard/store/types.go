package store

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/catalog/options"
)

// NilUUID is used as api_key_id in usage rows of session-authenticated calls.
const NilUUID = "00000000-0000-0000-0000-000000000000"

// User is a local account.
type User struct {
	ID                 string     `json:"id"`
	Email              string     `json:"email"`
	Name               string     `json:"name"`
	Role               string     `json:"role"`
	Disabled           bool       `json:"disabled"`
	MustChangePassword bool       `json:"must_change_password"`
	PasswordHash       string     `json:"-"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	LastLoginAt        *time.Time `json:"last_login_at"`
}

// APIKey is a stored API key (the secret itself is never stored).
type APIKey struct {
	ID                 string     `json:"id"`
	UserID             string     `json:"user_id"`
	UserEmail          string     `json:"user_email,omitempty"`
	Name               string     `json:"name"`
	Prefix             string     `json:"prefix"`
	Hash               string     `json:"-"`
	Scopes             []string   `json:"scopes"`
	AllModels          bool       `json:"all_models"`
	DeploymentIDs      []string   `json:"deployment_ids"`
	ExpiresAt          *time.Time `json:"expires_at"`
	RateLimitPerMinute *int       `json:"rate_limit_per_minute"`
	// ModelRateLimits maps deployment ids to requests per minute. An entry
	// replaces RateLimitPerMinute for that model and is counted separately.
	ModelRateLimits map[string]int `json:"model_rate_limits"`
	LastUsedAt      *time.Time     `json:"last_used_at"`
	CreatedAt       time.Time      `json:"created_at"`
}

// Limits are node resource budgets (mirror of the proto message; JSON shape
// of the API). 0 = unset.
type Limits struct {
	MaxRAMBytes     int64 `json:"max_ram_bytes"`
	MaxVRAMBytes    int64 `json:"max_vram_bytes"`
	MaxDiskBytes    int64 `json:"max_disk_bytes"`
	MaxLoadedModels int32 `json:"max_loaded_models"`
	NumParallel     int32 `json:"num_parallel"`
	CPUThreads      int32 `json:"cpu_threads"`
	// RAMOvercommit is a dashboard-only scheduling setting (never sent to
	// nodes, unused in ceilings): reservations may add up to this multiple
	// of the RAM budget. 0 = use the instance default
	// (Settings.DefaultRAMOvercommit).
	RAMOvercommit float64 `json:"ram_overcommit,omitempty"`
}

// GPU is a GPU reported by a node.
type GPU struct {
	Vendor    string `json:"vendor"`
	Name      string `json:"name"`
	VRAMBytes int64  `json:"vram_bytes"`
}

// Hardware is the detected node hardware.
type Hardware struct {
	CPUCores       int32  `json:"cpu_cores"`
	RAMBytes       int64  `json:"ram_bytes"`
	GPUs           []GPU  `json:"gpus"`
	DiskFreeBytes  int64  `json:"disk_free_bytes"`
	DiskTotalBytes int64  `json:"disk_total_bytes"`
	OS             string `json:"os"`
	Arch           string `json:"arch"`
}

// VRAMBytes sums the VRAM of all GPUs.
func (h Hardware) VRAMBytes() int64 {
	var n int64
	for _, g := range h.GPUs {
		n += g.VRAMBytes
	}
	return n
}

// DriverInfo is a node driver's state.
type DriverInfo struct {
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Healthy      bool     `json:"healthy"`
	Message      string   `json:"message"`
	Capabilities []string `json:"capabilities"`
}

// LoadedModel is a model loaded on a node.
type LoadedModel struct {
	Driver    string     `json:"driver"`
	Model     string     `json:"model"`
	SizeBytes int64      `json:"size_bytes"`
	VRAMBytes int64      `json:"vram_bytes"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// NodeUsage is the latest heartbeat.
type NodeUsage struct {
	RAMUsedBytes  int64      `json:"ram_used_bytes"`
	VRAMUsedBytes int64      `json:"vram_used_bytes"`
	DiskUsedBytes int64      `json:"disk_used_bytes"`
	DiskFreeBytes int64      `json:"disk_free_bytes"`
	UpdatedAt     *time.Time `json:"updated_at"`
}

// Node is an enrolled node.
type Node struct {
	ID             string
	Name           string
	Hostname       string
	AdvertiseURL   string
	AgentVersion   string
	CertSerial     *string
	CertNotAfter   *time.Time
	PrevCertSerial *string
	RenewedAt      *time.Time
	Hardware       Hardware
	Drivers        []DriverInfo
	Ceilings       Limits
	Limits         Limits
	Usage          NodeUsage
	LoadedModels   []LoadedModel
	Revision       int64
	ConnectedAt    *time.Time
	LastSeenAt     *time.Time
	CreatedAt      time.Time
}

// Revoked reports whether the node has no valid certificate.
func (n *Node) Revoked() bool { return n.CertSerial == nil }

// SerialAccepted reports whether a presented certificate serial is valid for
// the node: the current serial, or the previous one within grace after a
// renewal (the node swaps its inference certificate asynchronously).
func (n *Node) SerialAccepted(serial string, now time.Time, grace time.Duration) bool {
	if n.CertSerial == nil {
		return false
	}
	if *n.CertSerial == serial {
		return true
	}
	return n.PrevCertSerial != nil && *n.PrevCertSerial == serial && n.RenewedAt != nil && now.Sub(*n.RenewedAt) < grace
}

// EnrollToken is a stored enrollment token (hash only).
type EnrollToken struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	NodeID       *string    `json:"node_id"`
	CreatedBy    *string    `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	UsedAt       *time.Time `json:"used_at"`
	UsedByNodeID *string    `json:"used_by_node_id"`
	Bootstrap    bool       `json:"bootstrap"`
}

// Deployment phases as stored (lowercase proto names).
const (
	PhasePending  = "pending"
	PhasePulling  = "pulling"
	PhaseReady    = "ready"
	PhaseFailed   = "failed"
	PhaseRemoving = "removing"
)

// Replica is the placement of a deployment on one node.
type Replica struct {
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	// Priority orders the replicas for routing: 1 is preferred, equal values
	// share the load.
	Priority        int       `json:"priority"`
	Revision        int64     `json:"revision"`
	Deleting        bool      `json:"deleting"`
	Phase           string    `json:"phase"`
	ProgressBytes   int64     `json:"progress_bytes"`
	TotalBytes      int64     `json:"total_bytes"`
	StatusMessage   string    `json:"status_message"`
	StatusRevision  int64     `json:"status_revision"`
	StatusUpdatedAt time.Time `json:"status_updated_at"`
}

// Deployment is a model deployed on one or more nodes.
type Deployment struct {
	ID             string
	Slug           string
	Name           string
	Driver         string
	TemplateID     *string
	Template       catalog.Template // snapshot
	Defaults       options.Values
	Limits         options.Limits
	AvailableToAll bool
	CreatedBy      *string
	CreatedByEmail string
	// Deleting marks the whole deployment for removal (single replicas have
	// their own flag).
	Deleting bool
	// Replicas are ordered by priority, then age. A stored deployment has at
	// least one.
	Replicas  []Replica
	Grants    []string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Replica returns the replica on a node (nil if there is none).
func (d *Deployment) Replica(nodeID string) *Replica {
	for i := range d.Replicas {
		if d.Replicas[i].NodeID == nodeID {
			return &d.Replicas[i]
		}
	}
	return nil
}

// Primary is the preferred replica: the first one that is not being removed
// (else the first; a zero Replica if there is none).
func (d *Deployment) Primary() Replica {
	for _, r := range d.Replicas {
		if !r.Deleting {
			return r
		}
	}
	if len(d.Replicas) > 0 {
		return d.Replicas[0]
	}
	return Replica{}
}

// Status is the replica that represents the state of the whole deployment:
// the first ready one (the model is usable as soon as one node has it), else
// the primary.
func (d *Deployment) Status() Replica {
	if !d.Deleting {
		for _, r := range d.Replicas {
			if !r.Deleting && r.Phase == PhaseReady {
				return r
			}
		}
	}
	return d.Primary()
}

// Phase is the phase of the whole deployment (see Status).
func (d *Deployment) Phase() string {
	if d.Deleting {
		return PhaseRemoving
	}
	if p := d.Status().Phase; p != "" {
		return p
	}
	return PhasePending
}

// AuditEntry is one audit log row.
type AuditEntry struct {
	ID         int64          `json:"id"`
	At         time.Time      `json:"at"`
	ActorID    *string        `json:"actor_id"`
	ActorEmail string         `json:"actor_email"`
	Action     string         `json:"action"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	IP         string         `json:"ip"`
	Detail     map[string]any `json:"detail"`
}

// UsageDelta is one increment of usage counters.
type UsageDelta struct {
	Hour             time.Time
	APIKeyID         string
	DeploymentID     string
	UserID           string
	Slug             string
	Requests         int64
	Errors           int64
	PromptTokens     int64
	CompletionTokens int64
	LatencyMSSum     int64
	ErrorCodes       map[string]int64 // error code -> count; nil when there were no errors
}

// UsageRow is an aggregated usage row (API shape).
type UsageRow struct {
	Bucket           *time.Time `json:"bucket"`
	DeploymentID     *string    `json:"deployment_id"`
	Slug             string     `json:"slug,omitempty"`
	APIKeyID         *string    `json:"api_key_id"`
	APIKeyName       string     `json:"api_key_name,omitempty"`
	UserID           *string    `json:"user_id"`
	Requests         int64      `json:"requests"`
	Errors           int64      `json:"errors"`
	PromptTokens     int64      `json:"prompt_tokens"`
	CompletionTokens int64      `json:"completion_tokens"`
	AvgLatencyMS     float64    `json:"avg_latency_ms"`
	// ErrorCodes splits Errors by error code (upstream_timeout,
	// client_canceled, upstream_error, ...). Errors recorded before this
	// breakdown existed are not included, so the sum can be lower than Errors.
	ErrorCodes map[string]int64 `json:"error_codes,omitempty"`
}

// Settings are the global runtime settings (admin-editable).
type Settings struct {
	AllowCustomModels   bool  `json:"allow_custom_models"`
	AllowURLFetch       bool  `json:"allow_url_fetch"`
	MaxBinaryInputBytes int64 `json:"max_binary_input_bytes"`
	// DefaultRateLimitPerMinute applies to API keys without an own limit and
	// to web sessions (per user); 0 = unlimited.
	DefaultRateLimitPerMinute int `json:"default_rate_limit_per_minute"`
	// DefaultConcurrencyPerKey caps concurrent inference requests per API key
	// (web sessions: per user); 0 = unlimited.
	DefaultConcurrencyPerKey int `json:"default_concurrency_per_key"`
	// MaxConcurrencyPerUser caps concurrent inference requests of all keys
	// and sessions of one user together; 0 = unlimited.
	MaxConcurrencyPerUser int `json:"max_concurrency_per_user"`
	// MaxAPIKeysPerUser caps the number of API keys a non-admin user may
	// own; 0 = unlimited.
	MaxAPIKeysPerUser int `json:"max_api_keys_per_user"`
	// DefaultRAMOvercommit is the ratio of reserved to available RAM the
	// scheduler allows on nodes without an own ram_overcommit (1 = none).
	DefaultRAMOvercommit float64 `json:"default_ram_overcommit"`
	// MaxQueuePerModel caps the requests waiting for a model's backend
	// slots on the dashboard; further requests get 429. 0 = unlimited.
	MaxQueuePerModel int `json:"max_queue_per_model"`
	// QueueTimeoutSeconds bounds how long a request waits for a backend
	// slot before it fails with 429; 0 = only the inference timeout.
	QueueTimeoutSeconds int `json:"queue_timeout_seconds"`
}

// DefaultSettings are used until an admin saves settings (and for fields
// missing from saved settings).
func DefaultSettings() Settings {
	return Settings{AllowCustomModels: false, AllowURLFetch: false, MaxBinaryInputBytes: 10 << 20,
		DefaultRateLimitPerMinute: 120, DefaultConcurrencyPerKey: 4, MaxConcurrencyPerUser: 8, MaxAPIKeysPerUser: 20,
		DefaultRAMOvercommit: 1, MaxQueuePerModel: 200, QueueTimeoutSeconds: 300}
}

// TruncateUTF8 returns s (made valid UTF-8) cut to at most n bytes at a rune
// boundary. PostgreSQL rejects invalid UTF-8, so strings from untrusted
// sources (nodes, backends) must never be cut in the middle of a character.
func TruncateUTF8(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// NewID returns a random (version 4) UUID in canonical lowercase form.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// ValidID reports whether s is a canonical lowercase UUID.
func ValidID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}
