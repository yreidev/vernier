package webembed

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAHandler_StaticAndFallback(t *testing.T) {
	memFS := fstest.MapFS{
		"index.html":        {Data: []byte("<html><body>SPA_ROOT</body></html>")},
		"assets/app-123.js": {Data: []byte("console.log('ok');")},
		"favicon.svg":       {Data: []byte("<svg></svg>")},
	}
	h := SPAHandlerFromFS(memFS)

	t.Run("serves static asset with immutable cache header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/app-123.js", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "console.log") {
			t.Fatalf("unexpected body: %q", rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Fatalf("expected immutable Cache-Control, got %q", cc)
		}
	})

	t.Run("falls back to index.html for client-side route", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/groups/default", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "SPA_ROOT") {
			t.Fatalf("expected index.html fallback, got %q", rec.Body.String())
		}
	})

	for _, apiPath := range []string{"/api/admin/unknown", "/v1/unknown", "/v1beta/models/foo"} {
		t.Run("returns 404 JSON for reserved path "+apiPath, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, apiPath, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("expected 404 for %s, got %d", apiPath, rec.Code)
			}
			if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("expected json content-type, got %q", rec.Header().Get("Content-Type"))
			}
		})
	}
}

func TestSPAHandler_DevEmptyDistFallback(t *testing.T) {
	h := SPAHandlerFromFS(fstest.MapFS{
		".gitkeep": {Data: []byte("")},
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "make build-web") {
		t.Fatalf("expected dev fallback hint, got %q", rec.Body.String())
	}

	// .gitkeep should not be served raw
	req2 := httptest.NewRequest(http.MethodGet, "/.gitkeep", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), "make build-web") {
		t.Fatalf("expected .gitkeep to fall back to dev HTML")
	}
}
