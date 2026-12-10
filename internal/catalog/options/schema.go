package options

import (
	"fmt"
	"math"
	"strings"
)

// JSONSchemaDialect is the "$schema" of documents produced by JSONSchema.
const JSONSchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// JSONSchema returns a JSON Schema (draft 2020-12) object describing the
// options a caller may send for a deployment of driver: every option with
// type, description, default (from defaults, else the backend default) and
// the effective bounds (schema ∩ limits). Fixed options are emitted as
// "const". additionalProperties is false, matching MergeOptions' rejection
// of unknown options. The result is a fresh map, safe to embed (e.g. as the
// "options" property of an MCP tool input schema) and to json.Marshal.
//
// defaults should be the merged template+deployment defaults and limits the
// effective limits (optionally including node ceilings).
func JSONSchema(driver string, defaults Values, limits Limits) (map[string]any, error) {
	if !KnownDriver(driver) {
		return nil, fmt.Errorf("options: unknown driver %q", driver)
	}
	nd, err := Normalize(driver, defaults)
	if err != nil {
		return nil, err
	}
	if err := ValidateLimits(driver, limits); err != nil {
		return nil, err
	}
	props := map[string]any{}
	for _, s := range Specs(driver) {
		b := intersect(Bound{Min: s.Min, Max: s.Max}, limits[s.Name])
		def, hasDef := nd[s.Name]
		if hasDef {
			def = s.clamp(def, b)
		} else if s.Default != nil {
			def, hasDef = s.clamp(s.Default, b), true
		}
		p := s.typeSchema(b)
		desc := s.Description
		if s.LoadTime {
			desc += " Changing it reloads the model."
		}
		if s.Type == TypeDuration && (b.Min != nil || b.Max != nil) {
			desc += " " + durationBoundText(b)
		}
		p["description"] = desc
		if b.Fixed {
			if !hasDef {
				continue // fixed to the backend default: not settable at all
			}
			p = map[string]any{"description": desc + " Fixed by the deployment.", "const": def}
		} else if hasDef {
			p["default"] = def
		}
		props[s.Name] = p
	}
	return map[string]any{
		"$schema":              JSONSchemaDialect,
		"title":                driver + " options",
		"type":                 "object",
		"additionalProperties": false,
		"properties":           props,
	}, nil
}

func (s Spec) typeSchema(b Bound) map[string]any {
	p := map[string]any{}
	switch s.Type {
	case TypeInt, TypeFloat:
		if s.Type == TypeInt {
			p["type"] = "integer"
		} else {
			p["type"] = "number"
		}
		lo, hi := b.Min, b.Max
		if s.Type == TypeInt {
			lo, hi = ceilPtr(lo), floorPtr(hi)
		}
		if len(s.Unlimited) > 0 && s.limitsMax(b) {
			// Sentinels mean "unlimited" and are not allowed under a max;
			// raise the minimum above them where they sit at the low end.
			for _, u := range s.Unlimited {
				if lo != nil && u >= *lo && u < *hi {
					nl := u + 1
					lo = &nl
				}
			}
		}
		if lo != nil {
			p["minimum"] = num(s.Type, *lo)
		}
		if hi != nil {
			p["maximum"] = num(s.Type, *hi)
		}
	case TypeBool:
		p["type"] = "boolean"
	case TypeString:
		p["type"] = "string"
		if s.MaxLen > 0 {
			p["maxLength"] = s.MaxLen
		}
		if s.Pattern != "" {
			p["pattern"] = s.Pattern
		}
	case TypeEnum:
		p["type"] = "string"
		p["enum"] = append([]string(nil), s.Enum...)
	case TypeStringList:
		item := map[string]any{"type": "string", "minLength": 1}
		if s.MaxItemLen > 0 {
			item["maxLength"] = s.MaxItemLen
		}
		arr := map[string]any{"type": "array", "items": item}
		if s.MaxLen > 0 {
			arr["maxItems"] = s.MaxLen
		}
		p["anyOf"] = []any{item, arr}
	case TypeDuration:
		p["anyOf"] = []any{
			map[string]any{"type": "string", "description": "Go duration, e.g. \"30m\", \"1h\", \"-1s\""},
			map[string]any{"type": "integer", "description": "seconds"},
		}
	case TypeBoolOrEnum:
		p["anyOf"] = []any{
			map[string]any{"type": "boolean"},
			map[string]any{"type": "string", "enum": append([]string(nil), s.Enum...)},
		}
	case TypeJSON:
		// any JSON value
	}
	return p
}

func durationBoundText(b Bound) string {
	var parts []string
	if b.Min != nil {
		parts = append(parts, fmt.Sprintf("at least %gs", *b.Min))
	}
	if b.Max != nil {
		parts = append(parts, fmt.Sprintf("at most %gs (negative/forever not allowed)", *b.Max))
	}
	return "Allowed: " + strings.Join(parts, ", ") + "."
}

func num(t Type, x float64) any {
	if t == TypeInt {
		return int64(x)
	}
	return x
}

func ceilPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := math.Ceil(*p)
	return &v
}

func floorPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := math.Floor(*p)
	return &v
}
