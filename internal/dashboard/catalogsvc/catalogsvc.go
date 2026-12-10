// Package catalogsvc serves the merged model catalog: the embedded,
// trusted baseline (templates/catalog.json) overlaid by optional https sources
// from MODELBOX_CATALOG_URLS (later sources override earlier ones by template
// id). Every source is strictly re-validated with internal/catalog; a source
// that fails keeps its last good copy.
package catalogsvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/templates"
)

// MaxCatalogBytes caps a fetched catalog.json.
const MaxCatalogBytes = 16 << 20

// SourceStatus describes one source (API shape).
type SourceStatus struct {
	URL           string     `json:"url"`
	OK            bool       `json:"ok"`
	TemplateCount int        `json:"template_count"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastAttemptAt *time.Time `json:"last_attempt_at"`
	LastError     string     `json:"last_error,omitempty"`
}

type source struct {
	status SourceStatus
	good   *catalog.Catalog
}

// Service holds the merged catalog.
type Service struct {
	urls   []string
	client *http.Client
	log    *slog.Logger

	reloadMu sync.Mutex // serializes reloads
	mu       sync.RWMutex
	embedded *catalog.Catalog
	sources  []*source
	merged   *catalog.Catalog
	origin   map[string]string // template id → source URL
}

// New loads the embedded catalog (an invalid embedded catalog is a build
// bug and returns an error) and prepares the remote sources; call Reload to
// fetch them.
func New(urls []string, log *slog.Logger) (*Service, error) {
	emb, err := templates.Catalog()
	if err != nil {
		return nil, fmt.Errorf("embedded catalog: %w", err)
	}
	s := &Service{urls: urls, log: log, embedded: emb, client: newClient()}
	for _, u := range urls {
		s.sources = append(s.sources, &source{status: SourceStatus{URL: u}})
	}
	s.rebuild()
	return s, nil
}

func newClient() *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return errors.New("redirect to non-https URL refused")
			}
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// SetHTTPClient replaces the fetch client (tests).
func (s *Service) SetHTTPClient(c *http.Client) { s.client = c }

// Reload fetches every remote source; failures keep the last good copy.
func (s *Service) Reload(ctx context.Context) {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	for _, src := range s.sources {
		now := time.Now().UTC()
		c, err := s.fetch(ctx, src.status.URL)
		s.mu.Lock()
		src.status.LastAttemptAt = &now
		if err != nil {
			src.status.OK = false
			src.status.LastError = err.Error()
			s.log.Warn("catalog source failed, keeping last good copy", "url", src.status.URL, "err", err)
		} else {
			src.good = c
			src.status.OK = true
			src.status.LastError = ""
			src.status.LastSuccessAt = &now
			src.status.TemplateCount = len(c.Templates)
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.rebuild()
	s.mu.Unlock()
}

func (s *Service) fetch(ctx context.Context, url string) (*catalog.Catalog, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxCatalogBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxCatalogBytes {
		return nil, fmt.Errorf("catalog larger than %d bytes", MaxCatalogBytes)
	}
	return catalog.Parse(data)
}

// rebuild merges embedded + good sources; s.mu must be held (or no
// concurrent access, as in New).
func (s *Service) rebuild() {
	cs := []*catalog.Catalog{s.embedded}
	origin := map[string]string{}
	for _, t := range s.embedded.Templates {
		origin[t.ID] = "embedded"
	}
	for _, src := range s.sources {
		if src.good != nil {
			cs = append(cs, src.good)
			for _, t := range src.good.Templates {
				origin[t.ID] = src.status.URL
			}
		}
	}
	s.merged = catalog.Merge(cs...)
	s.origin = origin
}

// Catalog returns the merged catalog (do not modify).
func (s *Service) Catalog() *catalog.Catalog {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.merged
}

// Get returns one template.
func (s *Service) Get(id string) (catalog.Template, bool) {
	return s.Catalog().Get(id)
}

// Origin returns the source a template came from.
func (s *Service) Origin(id string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.origin[id]
}

// Sources returns the status of the embedded and all remote sources.
func (s *Service) Sources() []SourceStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []SourceStatus{{URL: "embedded", OK: true, TemplateCount: len(s.embedded.Templates), LastSuccessAt: &s.embedded.GeneratedAt}}
	for _, src := range s.sources {
		out = append(out, src.status)
	}
	return out
}
