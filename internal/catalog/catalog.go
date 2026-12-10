package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// SchemaVersion is the catalog.json schema version.
const SchemaVersion = 1

// maxTemplateBytes caps a single template file.
const maxTemplateBytes = 256 << 10

// Catalog is the content of catalog.json. Templates are sorted by id and
// unique.
type Catalog struct {
	Schema      int        `json:"schema"`
	GeneratedAt time.Time  `json:"generated_at"`
	Templates   []Template `json:"templates"`
}

// New validates templates, rejects duplicate ids and returns a catalog
// sorted by id. The templates are cloned.
func New(templates []Template, generatedAt time.Time) (*Catalog, error) {
	c := &Catalog{Schema: SchemaVersion, GeneratedAt: generatedAt.UTC(), Templates: make([]Template, 0, len(templates))}
	var errs []error
	seen := map[string]bool{}
	for _, t := range templates {
		t = t.Clone()
		if err := t.Validate(); err != nil {
			errs = append(errs, err)
			continue
		}
		if seen[t.ID] {
			errs = append(errs, fmt.Errorf("duplicate template id %q", t.ID))
			continue
		}
		seen[t.ID] = true
		c.Templates = append(c.Templates, t)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	c.sort()
	return c, nil
}

// Parse decodes and validates a catalog.json document. Unknown fields,
// unsupported schema versions, invalid templates and duplicate ids are
// errors. Use it for the embedded catalog and every remote source.
func Parse(data []byte) (*Catalog, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw Catalog
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("catalog: decode: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("catalog: trailing data after JSON document")
	}
	if raw.Schema != SchemaVersion {
		return nil, fmt.Errorf("catalog: unsupported schema %d (want %d)", raw.Schema, SchemaVersion)
	}
	c, err := New(raw.Templates, raw.GeneratedAt)
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	return c, nil
}

// Marshal encodes the catalog deterministically (sorted templates, sorted
// map keys, two-space indentation, trailing newline).
func (c *Catalog) Marshal() ([]byte, error) {
	cp := *c
	cp.Templates = slices.Clone(c.Templates)
	cp.sort()
	if cp.Templates == nil {
		cp.Templates = []Template{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cp); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// SameContent reports whether two catalogs have identical schema and
// templates (GeneratedAt is ignored).
func (c *Catalog) SameContent(o *Catalog) bool {
	if c == nil || o == nil {
		return c == o
	}
	a, errA := json.Marshal(struct {
		S int
		T []Template
	}{c.Schema, c.Templates})
	b, errB := json.Marshal(struct {
		S int
		T []Template
	}{o.Schema, o.Templates})
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// Get returns a copy of the template with the given id.
func (c *Catalog) Get(id string) (Template, bool) {
	i := sort.Search(len(c.Templates), func(i int) bool { return c.Templates[i].ID >= id })
	if i < len(c.Templates) && c.Templates[i].ID == id {
		return c.Templates[i].Clone(), true
	}
	return Template{}, false
}

// IDs returns all template ids in order.
func (c *Catalog) IDs() []string {
	ids := make([]string, len(c.Templates))
	for i, t := range c.Templates {
		ids[i] = t.ID
	}
	return ids
}

// Merge combines catalogs; a template in a later catalog replaces one with
// the same id from an earlier catalog. Nil catalogs are skipped.
// GeneratedAt is the latest of the inputs. Inputs must already be valid
// (as returned by New or Parse).
func Merge(cs ...*Catalog) *Catalog {
	byID := map[string]Template{}
	out := &Catalog{Schema: SchemaVersion}
	for _, c := range cs {
		if c == nil {
			continue
		}
		if c.GeneratedAt.After(out.GeneratedAt) {
			out.GeneratedAt = c.GeneratedAt
		}
		for _, t := range c.Templates {
			byID[t.ID] = t.Clone()
		}
	}
	out.Templates = make([]Template, 0, len(byID))
	for _, t := range byID {
		out.Templates = append(out.Templates, t)
	}
	out.sort()
	return out
}

func (c *Catalog) sort() {
	sort.Slice(c.Templates, func(i, j int) bool { return c.Templates[i].ID < c.Templates[j].ID })
}

// ParseTemplate strictly decodes one YAML template (unknown fields and
// multiple documents are errors) and validates it.
func ParseTemplate(data []byte) (Template, error) {
	if len(data) > maxTemplateBytes {
		return Template{}, fmt.Errorf("template larger than %d bytes", maxTemplateBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var t Template
	if err := dec.Decode(&t); err != nil {
		if err == io.EOF {
			return Template{}, errors.New("empty template")
		}
		return Template{}, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		return Template{}, errors.New("template must contain exactly one YAML document")
	}
	if err := t.Validate(); err != nil {
		return Template{}, err
	}
	return t, nil
}

// LoadDir loads every *.yaml / *.yml file of dir (non-recursive). Each file
// name (without extension) must equal the template id. Errors of all files
// are joined.
func LoadDir(dir string) ([]Template, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var (
		out  []Template
		errs []error
	)
	for _, e := range entries {
		name := e.Name()
		ext := filepath.Ext(name)
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		t, err := ParseTemplate(data)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if want := strings.TrimSuffix(name, ext); t.ID != want {
			errs = append(errs, fmt.Errorf("%s: id %q must equal file name %q", name, t.ID, want))
			continue
		}
		out = append(out, t)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
