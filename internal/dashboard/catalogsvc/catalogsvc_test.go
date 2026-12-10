package catalogsvc

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/templates"
)

func TestReloadOverridesAndKeepsLastGood(t *testing.T) {
	emb, err := templates.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	tpl, _ := emb.Get("qwen3-0.6b")
	tpl.Name = "Overridden"
	extra, err := catalog.New([]catalog.Template{tpl}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	good, _ := extra.Marshal()
	var mode atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			w.Write(good)
		case 1:
			w.Write([]byte(`{"schema":1,"templates":[{"id":"x"}]}`)) // invalid
		default:
			http.Error(w, "down", 500)
		}
	}))
	defer srv.Close()

	s, err := New([]string{srv.URL + "/catalog.json"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.SetHTTPClient(srv.Client())
	if got, _ := s.Get("qwen3-0.6b"); got.Name == "Overridden" {
		t.Fatal("override before reload")
	}
	s.Reload(context.Background())
	if got, _ := s.Get("qwen3-0.6b"); got.Name != "Overridden" {
		t.Fatalf("override not applied: %q", got.Name)
	}
	if s.Origin("qwen3-0.6b") != srv.URL+"/catalog.json" || s.Origin("bge-m3") != "embedded" {
		t.Error("origin tracking wrong")
	}
	if len(s.Catalog().Templates) != len(emb.Templates) {
		t.Error("merge changed template count")
	}
	for _, m := range []int32{1, 2} {
		mode.Store(m)
		s.Reload(context.Background())
		if got, _ := s.Get("qwen3-0.6b"); got.Name != "Overridden" {
			t.Fatalf("mode %d: last good copy lost", m)
		}
		st := s.Sources()
		if len(st) != 2 || st[1].OK || st[1].LastError == "" || st[1].LastSuccessAt == nil {
			t.Fatalf("mode %d: status %+v", m, st[1])
		}
	}
}
