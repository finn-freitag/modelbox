package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/finn-freitag/modelbox/internal/dashboard/config"
)

// TestEveryRouteDocumented checks that docs/openapi.yaml documents every
// registered route (method + path) and that it documents no route that does
// not exist.
func TestEveryRouteDocumented(t *testing.T) {
	data, err := os.ReadFile("../../../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("http://localhost:8080")
	a := New(nil, nil, http.NotFoundHandler(), http.NotFoundHandler(), &config.Config{PublicURL: u}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	registered := map[string]bool{}
	for _, r := range a.Routes() {
		key := strings.ToLower(r.Method) + " " + r.Path
		registered[key] = true
		ops, ok := spec.Paths[r.Path]
		if !ok {
			t.Errorf("route %s %s missing from docs/openapi.yaml", r.Method, r.Path)
			continue
		}
		if _, ok := ops[strings.ToLower(r.Method)]; !ok {
			t.Errorf("method %s of %s missing from docs/openapi.yaml", r.Method, r.Path)
		}
	}
	for path, ops := range spec.Paths {
		for m := range ops {
			switch m {
			case "get", "post", "put", "patch", "delete":
				if !registered[m+" "+path] {
					t.Errorf("docs/openapi.yaml documents %s %s which is not registered", strings.ToUpper(m), path)
				}
			}
		}
	}
}
