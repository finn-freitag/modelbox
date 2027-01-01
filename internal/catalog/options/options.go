// Package options defines the per-driver schema of adjustable model options
// (ollama sampling/runner options, whisper.cpp decoding parameters, image
// generation parameters) and the rules for combining them:
//
//	template defaults → deployment defaults → request options
//
// bounded by template/deployment limits and node ceilings. It is shared by
// the catalog validator, the dashboard gateway (per-request merge), the
// native API's schema endpoint and the MCP tool schemas.
//
// Canonical value types after Normalize: TypeInt → int64, TypeFloat →
// float64, TypeBool → bool, TypeString/TypeEnum → string, TypeStringList →
// []string, TypeDuration → string (Go duration) or int64 (seconds),
// TypeBoolOrEnum → bool or string, TypeJSON → any JSON value as decoded by
// encoding/json (map[string]any, []any, float64, string, bool).
package options

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Type is the value type of an option.
type Type string

// Option value types.
const (
	TypeInt        Type = "integer"
	TypeFloat      Type = "number"
	TypeBool       Type = "boolean"
	TypeString     Type = "string"
	TypeEnum       Type = "enum"         // one of Spec.Enum
	TypeStringList Type = "string_list"  // a string or a list of strings
	TypeDuration   Type = "duration"     // Go duration string or seconds; negative = unlimited
	TypeBoolOrEnum Type = "bool_or_enum" // bool or one of Spec.Enum
	TypeJSON       Type = "json"         // any JSON value
)

// Placement tells the gateway where an option goes in the backend request.
type Placement string

// Placements.
const (
	PlacementOptions Placement = "options" // ollama "options" object
	PlacementRequest Placement = "request" // ollama top-level request field
	PlacementForm    Placement = "form"    // whisper.cpp multipart form field
	PlacementImage   Placement = "image"   // options of an image job (sdcpp, rembg)
)

// Spec describes one adjustable option of a driver.
type Spec struct {
	Name        string
	Type        Type
	Description string
	// Min/Max are hard bounds for numeric types (TypeDuration: seconds).
	Min, Max *float64
	// Unlimited lists sentinel values meaning "no limit / automatic"
	// (e.g. num_predict -1). They count as exceeding any Max.
	Unlimited []float64
	// Enum lists allowed strings for TypeEnum and TypeBoolOrEnum.
	Enum []string
	// MaxLen caps string length (TypeString), list length
	// (TypeStringList) or encoded size in bytes (TypeJSON).
	MaxLen int
	// MaxItemLen caps the length of each TypeStringList element.
	MaxItemLen int
	// Pattern is a regexp TypeString values must match.
	Pattern string
	// Default is the backend's default (informational, canonical type);
	// nil means the backend decides (model/server dependent).
	Default any
	// LoadTime marks options whose change reloads the model.
	LoadTime bool
	// DeploymentLevel marks options that affect every user of a deployment
	// (model reloads, memory, keep-alive). Requests may not change them
	// unless the deployment limits mark them Adjustable (M4).
	DeploymentLevel bool
	Placement       Placement
	// Applies lists endpoint kinds (ApplyChat, ...) the option is used by.
	Applies []string
}

var registry = map[string]map[string]Spec{}

var patterns = map[string]*regexp.Regexp{}

func init() {
	for driver, list := range map[string][]Spec{DriverOllama: ollamaSpecs, DriverWhisperCPP: whisperSpecs, DriverSDCPP: sdcppSpecs, DriverRembg: rembgSpecs} {
		m := make(map[string]Spec, len(list))
		for _, s := range list {
			if _, dup := m[s.Name]; dup {
				panic("options: duplicate spec " + driver + "." + s.Name)
			}
			if s.Pattern != "" {
				patterns[s.Pattern] = regexp.MustCompile(s.Pattern)
			}
			if s.LoadTime && !s.DeploymentLevel {
				panic("options: load-time option " + driver + "." + s.Name + " must be deployment-level")
			}
			m[s.Name] = s
		}
		registry[driver] = m
	}
}

// Drivers returns the names of drivers with an option schema, sorted.
func Drivers() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// KnownDriver reports whether driver has an option schema.
func KnownDriver(driver string) bool { _, ok := registry[driver]; return ok }

// Specs returns the option specs of driver sorted by name (nil if unknown).
func Specs(driver string) []Spec {
	m := registry[driver]
	out := make([]Spec, 0, len(m))
	for _, s := range m {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Names returns the option names of driver, sorted.
func Names(driver string) []string {
	m := registry[driver]
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Lookup returns the spec of one option.
func Lookup(driver, name string) (Spec, bool) {
	s, ok := registry[driver][name]
	return s, ok
}

// Values maps option names to values.
type Values map[string]any

// Bound restricts an option. Min/Max apply to numeric options (durations in
// seconds); Fixed forbids callers to change the option from its default.
// Adjustable (deployment limits only, deployment-level options only) lets
// callers change a deployment-level option per request within the bounds.
type Bound struct {
	Min        *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max        *float64 `yaml:"max,omitempty" json:"max,omitempty"`
	Fixed      bool     `yaml:"fixed,omitempty" json:"fixed,omitempty"`
	Adjustable bool     `yaml:"adjustable,omitempty" json:"adjustable,omitempty"`
}

// Limits maps option names to bounds.
type Limits map[string]Bound

// Error describes a rejected option. Allowed is set for unknown options.
type Error struct {
	// Layer names the input that contained the option ("request",
	// "template defaults", ...); empty for single-layer functions.
	Layer   string
	Option  string
	Reason  string
	Allowed []string
}

func (e *Error) Error() string {
	var b strings.Builder
	if e.Layer != "" {
		b.WriteString(e.Layer)
		b.WriteString(": ")
	}
	fmt.Fprintf(&b, "option %q: %s", e.Option, e.Reason)
	if len(e.Allowed) > 0 {
		fmt.Fprintf(&b, " (allowed: %s)", strings.Join(e.Allowed, ", "))
	}
	return b.String()
}

// Normalize validates v against the driver schema (known names, types,
// hard bounds, enums, patterns) and returns a copy with canonical value
// types. Problems are reported as *Error, checking names in sorted order.
func Normalize(driver string, v Values) (Values, error) {
	m, ok := registry[driver]
	if !ok {
		return nil, fmt.Errorf("options: unknown driver %q", driver)
	}
	out := make(Values, len(v))
	for _, name := range sortedKeys(v) {
		spec, ok := m[name]
		if !ok {
			return nil, &Error{Option: name, Reason: "unknown option", Allowed: Names(driver)}
		}
		cv, err := spec.normalize(v[name])
		if err != nil {
			return nil, &Error{Option: name, Reason: err.Error()}
		}
		if err := spec.checkBound(cv, Bound{Min: spec.Min, Max: spec.Max}); err != nil {
			return nil, &Error{Option: name, Reason: err.Error()}
		}
		out[name] = cv
	}
	return out, nil
}

// ParseStrings converts string-encoded values (multipart form fields,
// query parameters, LoadParams.extra) to typed values and normalizes them.
// TypeStringList accepts a JSON array or a single string; TypeJSON must be
// valid JSON unless it is a bare word like json.
func ParseStrings(driver string, in map[string]string) (Values, error) {
	m, ok := registry[driver]
	if !ok {
		return nil, fmt.Errorf("options: unknown driver %q", driver)
	}
	raw := make(Values, len(in))
	for name, s := range in {
		spec, ok := m[name]
		if !ok {
			return nil, &Error{Option: name, Reason: "unknown option", Allowed: Names(driver)}
		}
		v, err := spec.parseString(s)
		if err != nil {
			return nil, &Error{Option: name, Reason: err.Error()}
		}
		raw[name] = v
	}
	return Normalize(driver, raw)
}

// FormatValue renders a canonical value as string (inverse of
// ParseStrings): numbers without exponent, bools as true/false, lists and
// JSON values as JSON.
func FormatValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

// ByPlacement splits canonical values by Spec.Placement (e.g. ollama
// "options" object vs. top-level request fields). Unknown names are dropped.
func ByPlacement(driver string, v Values) map[Placement]Values {
	out := map[Placement]Values{}
	for name, val := range v {
		spec, ok := registry[driver][name]
		if !ok {
			continue
		}
		if out[spec.Placement] == nil {
			out[spec.Placement] = Values{}
		}
		out[spec.Placement][name] = val
	}
	return out
}

// ValidateLimits checks that every bound names a known option, Min/Max are
// only used on numeric options and Min ≤ Max.
func ValidateLimits(driver string, l Limits) error {
	m, ok := registry[driver]
	if !ok {
		return fmt.Errorf("options: unknown driver %q", driver)
	}
	for _, name := range sortedKeys(l) {
		spec, ok := m[name]
		if !ok {
			return &Error{Option: name, Reason: "unknown option", Allowed: Names(driver)}
		}
		b := l[name]
		if (b.Min != nil || b.Max != nil) && !spec.numeric() {
			return &Error{Option: name, Reason: "min/max only apply to numeric options"}
		}
		if b.Adjustable && !spec.DeploymentLevel {
			return &Error{Option: name, Reason: "adjustable only applies to deployment-level options (" + strings.Join(DeploymentLevelNames(driver), ", ") + "); other options are adjustable unless fixed"}
		}
		if b.Adjustable && b.Fixed {
			return &Error{Option: name, Reason: "an option cannot be both fixed and adjustable"}
		}
		if b.Min != nil && b.Max != nil && *b.Min > *b.Max {
			return &Error{Option: name, Reason: fmt.Sprintf("min %v > max %v", *b.Min, *b.Max)}
		}
		for _, x := range []*float64{b.Min, b.Max} {
			if x != nil && (math.IsNaN(*x) || math.IsInf(*x, 0)) {
				return &Error{Option: name, Reason: "bound must be finite"}
			}
		}
	}
	return nil
}

// DeploymentLevelNames lists the deployment-level options of driver, sorted.
func DeploymentLevelNames(driver string) []string {
	var out []string
	for _, s := range Specs(driver) {
		if s.DeploymentLevel {
			out = append(out, s.Name)
		}
	}
	return out
}

// IntersectLimits returns the tightest combination of the given limits:
// the larger Min, the smaller Max, Fixed if any is fixed, Adjustable if any
// layer (in practice: the deployment) marks it adjustable. Nil inputs are
// skipped.
func IntersectLimits(ls ...Limits) Limits {
	out := Limits{}
	for _, l := range ls {
		for name, b := range l {
			out[name] = intersect(out[name], b)
		}
	}
	return out
}

func intersect(a, b Bound) Bound {
	r := Bound{Min: a.Min, Max: a.Max, Fixed: a.Fixed || b.Fixed, Adjustable: a.Adjustable || b.Adjustable}
	if b.Min != nil && (r.Min == nil || *b.Min > *r.Min) {
		r.Min = b.Min
	}
	if b.Max != nil && (r.Max == nil || *b.Max < *r.Max) {
		r.Max = b.Max
	}
	return r
}

// ValidateDefaults strictly checks defaults (e.g. deployment defaults set
// by an installer, or template defaults) against the schema and limits:
// unlike MergeOptions nothing is clamped.
func ValidateDefaults(driver string, defaults Values, limits Limits) error {
	nv, err := Normalize(driver, defaults)
	if err != nil {
		return err
	}
	for _, name := range sortedKeys(nv) {
		spec := registry[driver][name]
		if err := spec.checkBound(nv[name], limits[name]); err != nil {
			return &Error{Option: name, Reason: err.Error()}
		}
	}
	return nil
}

// MergeOptions computes the effective options of one inference request.
//
//  1. Every layer is normalized; unknown options or schema violations are
//     rejected (*Error with Layer set).
//  2. Effective bounds = schema bounds ∩ limits ∩ nodeCeilings.
//  3. Defaults = templateDefaults overlaid by deploymentDefaults. Default
//     values outside the effective bounds are clamped (not rejected), so a
//     node ceiling never makes a deployment unusable. An option without
//     default whose backend default (Spec.Default) violates the bounds is
//     set to the clamped backend default (e.g. num_thread 0=auto under a
//     node ceiling of 4 becomes 4).
//  4. Request values must lie within the effective bounds and must not
//     change Fixed options; violations are rejected. Deployment-level
//     options (Spec.DeploymentLevel: load-time options and keep_alive) may
//     only be changed when the limits mark them Adjustable – otherwise only
//     their current effective value is accepted (a no-op) – and keep_alive
//     may never be negative ("forever") in a request.
//  5. Result = defaults overlaid by request.
//
// limits are the deployment's effective limits (use IntersectLimits to
// combine template and deployment limits); nodeCeilings are server-side
// caps derived from the node (e.g. {"num_thread": {Max: cpu_threads}}).
// Unbounded options absent from all layers stay absent (backend default).
func MergeOptions(driver string, templateDefaults, deploymentDefaults, request Values, limits, nodeCeilings Limits) (Values, error) {
	return MergeRequest(driver, templateDefaults, deploymentDefaults, request, limits, nodeCeilings, nil)
}

// MergeRequest is MergeOptions with additional requestCeilings that bound
// request values only (not inherited defaults), e.g. a node-derived num_ctx
// ceiling for adjustable deployments.
func MergeRequest(driver string, templateDefaults, deploymentDefaults, request Values, limits, nodeCeilings, requestCeilings Limits) (Values, error) {
	m, ok := registry[driver]
	if !ok {
		return nil, fmt.Errorf("options: unknown driver %q", driver)
	}
	layers := []struct {
		name string
		v    Values
	}{{"template defaults", templateDefaults}, {"deployment defaults", deploymentDefaults}, {"request", request}}
	norm := make([]Values, len(layers))
	for i, l := range layers {
		nv, err := Normalize(driver, l.v)
		if err != nil {
			if e, ok := err.(*Error); ok {
				e.Layer = l.name
			}
			return nil, err
		}
		norm[i] = nv
	}
	bounds := IntersectLimits(limits, nodeCeilings)

	out := Values{}
	for _, name := range sortedKeys(m) {
		spec := m[name]
		b := intersect(Bound{Min: spec.Min, Max: spec.Max}, bounds[name])
		def, hasDef := norm[1][name]
		if !hasDef {
			def, hasDef = norm[0][name]
		}
		if hasDef {
			out[name] = spec.clamp(def, b)
		} else if spec.Default != nil && (b.Min != nil || b.Max != nil) && spec.checkBound(spec.Default, b) != nil {
			out[name] = spec.clamp(spec.Default, b)
		}
		rv, inReq := norm[2][name]
		if !inReq {
			continue
		}
		cur, has := out[name]
		same := has && equalValues(cur, rv)
		if b.Fixed && !same {
			return nil, &Error{Layer: "request", Option: name, Reason: "option is fixed by the deployment and cannot be changed"}
		}
		if spec.DeploymentLevel {
			if !b.Adjustable && !same {
				return nil, &Error{Layer: "request", Option: name, Reason: "option is set per deployment (it reloads the model or holds memory for all users) " +
					"and cannot be changed per request unless the deployment marks it adjustable"}
			}
			if secs, ok := durationSeconds(rv); ok && spec.Type == TypeDuration && secs < 0 && !same {
				return nil, &Error{Layer: "request", Option: name, Reason: "negative (forever) is not allowed in requests"}
			}
			b = intersect(b, requestCeilings[name])
			b = capRequestDuration(spec, b)
		}
		if err := spec.checkBound(rv, b); err != nil {
			return nil, &Error{Layer: "request", Option: name, Reason: err.Error()}
		}
		out[name] = rv
	}
	return out, nil
}

// DefaultMaxRequestKeepAlive caps an adjustable duration option (keep_alive)
// in requests when the limits set no explicit max (M4): a request must not
// pin a model for years.
const DefaultMaxRequestKeepAlive = 24 * 60 * 60 // seconds

func capRequestDuration(spec Spec, b Bound) Bound {
	if spec.Type == TypeDuration && b.Max == nil {
		mx := float64(DefaultMaxRequestKeepAlive)
		b.Max = &mx
	}
	return b
}

// --- per-spec helpers -------------------------------------------------------

func (s Spec) numeric() bool {
	return s.Type == TypeInt || s.Type == TypeFloat || s.Type == TypeDuration
}

// number returns the numeric value used for bound checks and whether it is
// an "unlimited" sentinel.
func (s Spec) number(v any) (x float64, unlimited, ok bool) {
	switch s.Type {
	case TypeInt:
		i, isInt := v.(int64)
		if !isInt {
			return 0, false, false
		}
		x = float64(i)
	case TypeFloat:
		fl, isF := v.(float64)
		if !isF {
			return 0, false, false
		}
		x = fl
	case TypeDuration:
		secs, ok := durationSeconds(v)
		if !ok {
			return 0, false, false
		}
		return secs, secs < 0, true
	default:
		return 0, false, false
	}
	return x, slices.Contains(s.Unlimited, x), true
}

func (s Spec) checkBound(v any, b Bound) error {
	x, unlimited, ok := s.number(v)
	if !ok {
		return nil
	}
	if unlimited {
		// Sentinels are valid schema values; only a Max tighter than the
		// schema maximum (a real limit) rules them out.
		if s.limitsMax(b) {
			return fmt.Errorf("value %s means unlimited but the maximum is %s", FormatValue(v), fmtNum(*b.Max))
		}
		return nil
	}
	if b.Min != nil && x < *b.Min {
		return fmt.Errorf("value %s is below the minimum %s", FormatValue(v), fmtNum(*b.Min))
	}
	if b.Max != nil && x > *b.Max {
		return fmt.Errorf("value %s exceeds the maximum %s", FormatValue(v), fmtNum(*b.Max))
	}
	return nil
}

// limitsMax reports whether b has a Max tighter than the schema maximum.
func (s Spec) limitsMax(b Bound) bool {
	return b.Max != nil && (s.Max == nil || *b.Max < *s.Max)
}

// clamp returns v limited to b (numeric options only; others unchanged).
func (s Spec) clamp(v any, b Bound) any {
	x, unlimited, ok := s.number(v)
	if !ok || s.checkBound(v, b) == nil {
		return v
	}
	switch {
	case unlimited || (b.Max != nil && x > *b.Max):
		x = *b.Max
	case b.Min != nil && x < *b.Min:
		x = *b.Min
	}
	switch s.Type {
	case TypeInt:
		if b.Max != nil && x == *b.Max {
			return int64(math.Floor(x))
		}
		return int64(math.Ceil(x))
	case TypeDuration:
		return int64(math.Floor(x))
	default:
		return x
	}
}

func (s Spec) normalize(v any) (any, error) {
	switch s.Type {
	case TypeInt:
		i, ok := toInt(v)
		if !ok {
			return nil, fmt.Errorf("expected integer, got %s", describe(v))
		}
		return i, nil
	case TypeFloat:
		fl, ok := toFloat(v)
		if !ok {
			return nil, fmt.Errorf("expected number, got %s", describe(v))
		}
		return fl, nil
	case TypeBool:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("expected boolean, got %s", describe(v))
		}
		return b, nil
	case TypeString:
		str, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expected string, got %s", describe(v))
		}
		if s.MaxLen > 0 && len(str) > s.MaxLen {
			return nil, fmt.Errorf("longer than %d bytes", s.MaxLen)
		}
		if s.Pattern != "" && !patterns[s.Pattern].MatchString(str) {
			return nil, fmt.Errorf("value %q does not match %s", str, s.Pattern)
		}
		return str, nil
	case TypeEnum:
		str, ok := v.(string)
		if !ok || !slices.Contains(s.Enum, str) {
			return nil, fmt.Errorf("expected one of %s, got %s", strings.Join(s.Enum, ", "), describe(v))
		}
		return str, nil
	case TypeStringList:
		return s.normalizeList(v)
	case TypeDuration:
		if str, ok := v.(string); ok {
			if _, err := time.ParseDuration(str); err != nil {
				return nil, fmt.Errorf("invalid duration %q (use e.g. \"30m\" or seconds)", str)
			}
			return str, nil
		}
		i, ok := toInt(v)
		if !ok {
			return nil, fmt.Errorf("expected duration string or integer seconds, got %s", describe(v))
		}
		return i, nil
	case TypeBoolOrEnum:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		if str, ok := v.(string); ok && slices.Contains(s.Enum, str) {
			return str, nil
		}
		return nil, fmt.Errorf("expected boolean or one of %s, got %s", strings.Join(s.Enum, ", "), describe(v))
	case TypeJSON:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("not JSON-encodable: %v", err)
		}
		if s.MaxLen > 0 && len(b) > s.MaxLen {
			return nil, fmt.Errorf("larger than %d bytes", s.MaxLen)
		}
		var out any
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	return nil, fmt.Errorf("unsupported type %s", s.Type)
}

func (s Spec) normalizeList(v any) (any, error) {
	var items []string
	switch x := v.(type) {
	case string:
		items = []string{x}
	case []string:
		items = slices.Clone(x)
	case []any:
		for _, e := range x {
			str, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("list element must be a string, got %s", describe(e))
			}
			items = append(items, str)
		}
	default:
		return nil, fmt.Errorf("expected string or list of strings, got %s", describe(v))
	}
	if s.MaxLen > 0 && len(items) > s.MaxLen {
		return nil, fmt.Errorf("more than %d entries", s.MaxLen)
	}
	for _, it := range items {
		if it == "" {
			return nil, fmt.Errorf("empty entry")
		}
		if s.MaxItemLen > 0 && len(it) > s.MaxItemLen {
			return nil, fmt.Errorf("entry longer than %d bytes", s.MaxItemLen)
		}
	}
	if items == nil {
		items = []string{}
	}
	return items, nil
}

func (s Spec) parseString(str string) (any, error) {
	switch s.Type {
	case TypeInt:
		i, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("expected integer, got %q", str)
		}
		return i, nil
	case TypeFloat:
		fl, err := strconv.ParseFloat(strings.TrimSpace(str), 64)
		if err != nil {
			return nil, fmt.Errorf("expected number, got %q", str)
		}
		return fl, nil
	case TypeBool:
		b, err := strconv.ParseBool(strings.TrimSpace(str))
		if err != nil {
			return nil, fmt.Errorf("expected boolean, got %q", str)
		}
		return b, nil
	case TypeDuration:
		if i, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64); err == nil {
			return i, nil
		}
		return str, nil
	case TypeBoolOrEnum:
		if b, err := strconv.ParseBool(str); err == nil {
			return b, nil
		}
		return str, nil
	case TypeStringList:
		if strings.HasPrefix(strings.TrimSpace(str), "[") {
			var l []string
			if err := json.Unmarshal([]byte(str), &l); err != nil {
				return nil, fmt.Errorf("invalid JSON list: %v", err)
			}
			return l, nil
		}
		return str, nil
	case TypeJSON:
		var v any
		if err := json.Unmarshal([]byte(str), &v); err != nil {
			return str, nil // bare word such as json
		}
		return v, nil
	default:
		return str, nil
	}
}

// --- generic helpers ----------------------------------------------------------

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint:
		return int64(x), x <= math.MaxInt64
	case uint8:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint32:
		return int64(x), true
	case uint64:
		return int64(x), x <= math.MaxInt64
	case float32:
		return toInt(float64(x))
	case float64:
		if x != math.Trunc(x) || math.IsInf(x, 0) || math.IsNaN(x) || math.Abs(x) > 1<<53 {
			return 0, false
		}
		return int64(x), true
	case json.Number:
		i, err := x.Int64()
		return i, err == nil
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case float32:
		return toFloat(float64(x))
	case json.Number:
		fl, err := x.Float64()
		return fl, err == nil
	}
	if i, ok := toInt(v); ok {
		return float64(i), true
	}
	return 0, false
}

func durationSeconds(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case string:
		d, err := time.ParseDuration(x)
		if err != nil {
			return 0, false
		}
		return d.Seconds(), true
	}
	return 0, false
}

func equalValues(a, b any) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ja) == string(jb)
}

func describe(v any) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprintf("%T %v", v, v)
}

func fmtNum(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
