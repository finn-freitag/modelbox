package catalog

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var decimalRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// Size is a byte count. In YAML and JSON it accepts either an integer
// number of bytes or a string with a binary unit suffix: "512M", "6G",
// "1.5GiB", "7GB", "100K", "2T" (K/M/G/T = 1024-based; an optional "i"
// and/or "B" suffix is ignored). JSON output is always the plain integer.
type Size int64

// ParseSize parses a size string such as "6G", "512M" or "1048576".
func ParseSize(s string) (Size, error) {
	orig := s
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	u := strings.ToUpper(s)
	u = strings.TrimSuffix(u, "B")
	u = strings.TrimSuffix(u, "I")
	mult := float64(1)
	if n := len(u); n > 0 {
		switch u[n-1] {
		case 'K':
			mult = 1 << 10
		case 'M':
			mult = 1 << 20
		case 'G':
			mult = 1 << 30
		case 'T':
			mult = 1 << 40
		}
		if mult != 1 {
			u = u[:n-1]
		}
	}
	u = strings.TrimSpace(u)
	if u == "" {
		return 0, fmt.Errorf("invalid size %q", orig)
	}
	if mult == 1 {
		n, err := strconv.ParseInt(u, 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid size %q", orig)
		}
		return Size(n), nil
	}
	if !decimalRe.MatchString(u) {
		return 0, fmt.Errorf("invalid size %q", orig)
	}
	f, err := strconv.ParseFloat(u, 64)
	if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) || f*mult > math.MaxInt64 {
		return 0, fmt.Errorf("invalid size %q", orig)
	}
	return Size(math.Round(f * mult)), nil
}

// Bytes returns the size as int64.
func (s Size) Bytes() int64 { return int64(s) }

// String formats the size with the largest exact binary unit ("6G",
// "512M", "1000").
func (s Size) String() string {
	units := []struct {
		suffix string
		n      int64
	}{{"T", 1 << 40}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10}}
	for _, u := range units {
		if s != 0 && int64(s)%u.n == 0 {
			return strconv.FormatInt(int64(s)/u.n, 10) + u.suffix
		}
	}
	return strconv.FormatInt(int64(s), 10)
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: size must be a scalar", n.Line)
	}
	v, err := ParseSize(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*s = v
	return nil
}

// MarshalYAML implements yaml.Marshaler (human-readable form).
func (s Size) MarshalYAML() (any, error) { return s.String(), nil }

// UnmarshalJSON accepts a number of bytes or a size string.
func (s *Size) UnmarshalJSON(b []byte) error {
	var str string
	if err := json.Unmarshal(b, &str); err == nil {
		v, err := ParseSize(str)
		if err != nil {
			return err
		}
		*s = v
		return nil
	}
	var n int64
	if err := json.Unmarshal(b, &n); err != nil || n < 0 {
		return fmt.Errorf("invalid size %s", b)
	}
	*s = Size(n)
	return nil
}

// MarshalJSON emits the plain byte count.
func (s Size) MarshalJSON() ([]byte, error) { return []byte(strconv.FormatInt(int64(s), 10)), nil }
