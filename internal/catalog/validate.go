package catalog

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/finn-freitag/modelbox/internal/catalog/options"
)

// AllowedDownloadHosts are the only hosts model artifacts may be fetched from.
var AllowedDownloadHosts = []string{"huggingface.co", "registry.ollama.ai"}

var (
	// IDPattern is the syntax of template ids (also used for deployment slugs).
	IDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,62}$`)

	// ollamaNameRe: library or namespaced registry.ollama.ai names
	// ("qwen3:0.6b", "library/qwen3", "user/model:tag") or Hugging Face GGUF
	// repos ("hf.co/user/repo[:quant]"). No other hosts.
	ollamaNameRe = regexp.MustCompile(
		`^(?:hf\.co/[A-Za-z0-9][A-Za-z0-9_.-]{0,95}/[A-Za-z0-9][A-Za-z0-9_.-]{0,95}` +
			`|(?:[a-z0-9][a-z0-9_-]{0,63}/)?[a-z0-9][a-z0-9_.-]{0,127})` +
			`(?::[A-Za-z0-9][A-Za-z0-9_.-]{0,127})?$`)
	ollamaDigestRe = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	sha256Re       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	// filenameRe: a single path element; ".." is rejected separately.
	filenameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	tagRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// Field length caps.
const (
	maxNameLen         = 100
	maxDescriptionLen  = 2000
	maxShortFieldLen   = 100
	maxSystemPromptLen = 16384
	maxTags            = 16
)

// ValidationError aggregates all problems found in one template or catalog.
type ValidationError struct {
	// Subject names what was validated, e.g. a template id or file name.
	Subject  string
	Problems []string
}

func (e *ValidationError) Error() string {
	s := strings.Join(e.Problems, "; ")
	if e.Subject != "" {
		return e.Subject + ": " + s
	}
	return s
}

type problems []string

func (p *problems) addf(format string, args ...any) { *p = append(*p, fmt.Sprintf(format, args...)) }

// ValidID reports whether s is a valid template id / slug.
func ValidID(s string) bool { return IDPattern.MatchString(s) }

// ValidateOllamaName checks an ollama model name (registry.ollama.ai library
// or namespaced name, or hf.co/<user>/<repo>[:quant]).
func ValidateOllamaName(name string) error {
	if len(name) > 200 || !ollamaNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid ollama model name %q (want e.g. \"qwen3:0.6b\" or \"hf.co/user/repo:Q4_K_M\")", name)
	}
	return nil
}

// NormalizeOllamaName returns the canonical short form Ollama uses in
// /api/tags and /api/ps: lowercase, without "registry.ollama.ai/" and
// "library/" prefixes, with ":latest" appended when no tag is given. Two names
// refer to the same model iff their normalized forms are equal.
func NormalizeOllamaName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "registry.ollama.ai/")
	n = strings.TrimPrefix(n, "library/")
	slash := strings.LastIndexByte(n, '/')
	if !strings.Contains(n[slash+1:], ":") {
		n += ":latest"
	}
	return n
}

// ValidateDownloadURL checks that raw is an https URL on an allowlisted
// host without credentials, explicit port, query or fragment.
func ValidateDownloadURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL %q: %v", raw, err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("URL %q must use https", raw)
	}
	if u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("URL %q must not contain credentials, port, query or fragment", raw)
	}
	if !slices.Contains(AllowedDownloadHosts, u.Host) {
		return fmt.Errorf("URL host %q not allowed (allowed: %s)", u.Host, strings.Join(AllowedDownloadHosts, ", "))
	}
	if u.Path == "" || u.Path == "/" || strings.Contains(u.Path, "/../") || strings.HasSuffix(u.Path, "/..") {
		return fmt.Errorf("URL %q has an invalid path", raw)
	}
	return nil
}

// ValidateFilename checks a model file name: one path element, no
// traversal, ending in .bin or .gguf.
func ValidateFilename(name string) error {
	if !filenameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid file name %q", name)
	}
	if !strings.HasSuffix(name, ".bin") && !strings.HasSuffix(name, ".gguf") {
		return fmt.Errorf("file name %q must end in .bin or .gguf", name)
	}
	return nil
}

// ValidateModelRef checks ref for driver. Ollama: valid name, optional
// "sha256:<hex>" digest, no file fields. whispercpp: allowlisted https URL,
// mandatory sha256, valid filename, no ollama fields. Use it for custom
// models as well.
func ValidateModelRef(driver string, ref ModelRef) error {
	var p problems
	switch driver {
	case DriverOllama:
		if err := ValidateOllamaName(ref.Name); err != nil {
			p.addf("model_ref.name: %v", err)
		}
		if ref.Digest != "" && !ollamaDigestRe.MatchString(ref.Digest) {
			p.addf("model_ref.digest: must be sha256:<64 lowercase hex>")
		}
		if ref.URL != "" || ref.SHA256 != "" || ref.Filename != "" {
			p.addf("model_ref: url/sha256/filename are not used by driver ollama")
		}
	case DriverWhisperCPP:
		if err := ValidateDownloadURL(ref.URL); err != nil {
			p.addf("model_ref.url: %v", err)
		}
		if !sha256Re.MatchString(ref.SHA256) {
			p.addf("model_ref.sha256: required, 64 lowercase hex characters")
		}
		if err := ValidateFilename(ref.Filename); err != nil {
			p.addf("model_ref.filename: %v", err)
		}
		if ref.Name != "" || ref.Digest != "" {
			p.addf("model_ref: name/digest are not used by driver whispercpp")
		}
	default:
		p.addf("unknown driver %q", driver)
	}
	if len(p) > 0 {
		return errors.New(strings.Join(p, "; "))
	}
	return nil
}

// driverCaps lists the capabilities each driver can serve.
var driverCaps = map[string][]Capability{
	DriverOllama:     {CapChat, CapCompletion, CapVision, CapEmbeddings, CapOCR, CapTools},
	DriverWhisperCPP: {CapSTT},
}

// Validate checks every field of t and canonicalizes t.Defaults (option
// values converted to their canonical types, see package options). All
// problems are reported together in a *ValidationError.
func (t *Template) Validate() error {
	var p problems
	if !ValidID(t.ID) {
		p.addf("id %q must match %s", t.ID, IDPattern)
	}
	checkText(&p, "name", t.Name, maxNameLen, true)
	checkText(&p, "vendor", t.Vendor, maxShortFieldLen, false)
	checkText(&p, "description", t.Description, maxDescriptionLen, false)
	checkText(&p, "license", t.License, maxShortFieldLen, true)
	if t.LicenseURL != "" {
		if u, err := url.Parse(t.LicenseURL); err != nil || u.Scheme != "https" || u.Host == "" {
			p.addf("license_url %q must be an https URL", t.LicenseURL)
		}
	}

	allowedCaps, knownDriver := driverCaps[t.Driver]
	if !knownDriver {
		p.addf("driver %q must be one of %s, %s", t.Driver, DriverOllama, DriverWhisperCPP)
	}
	if len(t.Capabilities) == 0 {
		p.addf("capabilities must not be empty")
	}
	seen := map[Capability]bool{}
	for _, c := range t.Capabilities {
		switch {
		case !slices.Contains(AllCapabilities, c):
			p.addf("unknown capability %q", c)
		case seen[c]:
			p.addf("duplicate capability %q", c)
		case knownDriver && !slices.Contains(allowedCaps, c):
			p.addf("capability %q not supported by driver %s", c, t.Driver)
		}
		seen[c] = true
	}

	if knownDriver {
		if err := ValidateModelRef(t.Driver, t.ModelRef); err != nil {
			p.addf("%v", err)
		}
	}

	if t.Requirements.RAM <= 0 {
		p.addf("requirements.ram must be > 0")
	}
	if t.Requirements.Disk <= 0 {
		p.addf("requirements.disk must be > 0")
	}
	if t.Requirements.VRAM < 0 {
		p.addf("requirements.vram must be >= 0")
	}

	if knownDriver {
		for name, b := range t.Limits {
			if b.Adjustable {
				// Only the operator of a deployment may let callers change
				// deployment-level options (M4); a catalog cannot.
				p.addf("limits: option %q: adjustable can only be set on a deployment", name)
			}
		}
		if err := options.ValidateLimits(t.Driver, t.Limits); err != nil {
			p.addf("limits: %v", err)
		} else if nd, err := options.Normalize(t.Driver, t.Defaults); err != nil {
			p.addf("defaults: %v", err)
		} else if err := options.ValidateDefaults(t.Driver, nd, t.Limits); err != nil {
			p.addf("defaults: %v", err)
		} else if len(nd) > 0 {
			t.Defaults = nd
		} else {
			t.Defaults = nil
		}
	}

	if len(t.Tags) > maxTags {
		p.addf("at most %d tags allowed", maxTags)
	}
	seenTag := map[string]bool{}
	for _, tag := range t.Tags {
		if !tagRe.MatchString(tag) {
			p.addf("tag %q must match %s", tag, tagRe)
		}
		if seenTag[tag] {
			p.addf("duplicate tag %q", tag)
		}
		seenTag[tag] = true
	}

	derived := MCPToolsFor(t.Capabilities)
	seenTool := map[string]bool{}
	for _, tool := range t.MCPTools {
		switch {
		case !slices.Contains(AllMCPTools, tool):
			p.addf("unknown mcp tool %q", tool)
		case seenTool[tool]:
			p.addf("duplicate mcp tool %q", tool)
		case !slices.Contains(derived, tool):
			p.addf("mcp tool %q requires a matching capability", tool)
		}
		seenTool[tool] = true
	}

	if len(t.SystemPrompt) > maxSystemPromptLen {
		p.addf("system_prompt longer than %d bytes", maxSystemPromptLen)
	}
	if t.SystemPrompt != "" && t.Driver == DriverWhisperCPP {
		p.addf("system_prompt is not supported by driver whispercpp (use defaults.prompt)")
	}

	if len(p) > 0 {
		subject := t.ID
		if subject == "" {
			subject = "template"
		}
		return &ValidationError{Subject: subject, Problems: p}
	}
	return nil
}

func checkText(p *problems, field, v string, maxLen int, required bool) {
	switch {
	case required && strings.TrimSpace(v) == "":
		p.addf("%s is required", field)
	case len(v) > maxLen:
		p.addf("%s longer than %d bytes", field, maxLen)
	}
}
