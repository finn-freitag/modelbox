package ollama

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/finn-freitag/modelbox/internal/drivers"
)

// ErrModelMismatch is returned by ValidateRequestBody when the request
// targets a model other than the deployment's.
var ErrModelMismatch = errors.New("request model does not match the deployment")

// ValidateRequestBody checks a proxied inference request body: it must be
// a single JSON object whose "model" field names the deployment's model
// (compared in normalized form, so "qwen3" == "qwen3:latest"). The node
// proxy calls it for every request before forwarding, so a caller holding a
// grant for one deployment cannot reach other models on the same backend.
//
// The check is deliberately stricter than Ollama's own JSON decoding (Go
// encoding/json: case-insensitive keys, last duplicate wins): any top-level
// key that case-insensitively equals "model" or "name" must be spelled in
// lowercase and appear at most once, so no parser differential can smuggle
// in another model name. "name" (legacy alias in /api/show etc.) must match
// too if present. Trailing data after the object is rejected.
func (d *Driver) ValidateRequestBody(dep *drivers.Deployment, upstreamPath string, body []byte) error {
	ref := dep.GetModelRef().GetOllama()
	if ref == nil || ref.GetName() == "" {
		return errors.New("deployment has no ollama model")
	}
	want := NormalizeName(ref.GetName())

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid JSON body: %v", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errors.New("request body must be a JSON object")
	}
	seen := map[string]bool{}
	var model string
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return fmt.Errorf("invalid JSON body: %v", err)
		}
		key, _ := kt.(string)
		special := strings.EqualFold(key, "model") || strings.EqualFold(key, "name")
		if !special {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return fmt.Errorf("invalid JSON body: %v", err)
			}
			continue
		}
		if key != "model" && key != "name" {
			return fmt.Errorf("field %q: use lowercase %q", key, strings.ToLower(key))
		}
		if seen[key] {
			return fmt.Errorf("duplicate field %q", key)
		}
		seen[key] = true
		var v any
		if err := dec.Decode(&v); err != nil {
			return fmt.Errorf("invalid JSON body: %v", err)
		}
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("field %q must be a string", key)
		}
		if NormalizeName(s) != want {
			return fmt.Errorf("%w: %q", ErrModelMismatch, s)
		}
		if key == "model" {
			model = s
		}
	}
	if _, err := dec.Token(); err != nil { // closing '}'
		return fmt.Errorf("invalid JSON body: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after JSON object")
	}
	if model == "" {
		return errors.New(`field "model" is required`)
	}
	return nil
}
