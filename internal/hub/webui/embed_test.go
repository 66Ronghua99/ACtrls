package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSPAFallbackAndAPIIsolation(t *testing.T) {
	h := Handler()

	// Unknown /api and /ws routes (including dot-segments and double slashes) must return 404, never index.html.
	for _, p := range []string{"/api", "/api/does-not-exist", "/ws", "/ws/unknown", "/x/../api/machines", "//api/machines", "/x/../ws/client"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s expected 404, got %d", p, rec.Code)
		}
	}

	// Non-GET/HEAD requests to SPA paths return 405.
	reqPost := httptest.NewRequest(http.MethodPost, "/m/m1/s/s1", nil)
	recPost := httptest.NewRecorder()
	h.ServeHTTP(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /m/m1/s/s1 expected 405, got %d", recPost.Code)
	}

	// Directory paths like /assets/ must not expose directory listings (fall back to SPA index.html).
	reqDir := httptest.NewRequest(http.MethodGet, "/assets/", nil)
	recDir := httptest.NewRecorder()
	h.ServeHTTP(recDir, reqDir)
	if recDir.Code != http.StatusOK || !strings.Contains(recDir.Body.String(), "ACtrls") {
		t.Fatalf("GET /assets/ expected SPA index.html, got status=%d", recDir.Code)
	}

	// SPA deep link returns index.html with security headers.
	reqSPA := httptest.NewRequest(http.MethodGet, "/m/m1/s/s1", nil)
	recSPA := httptest.NewRecorder()
	h.ServeHTTP(recSPA, reqSPA)
	if recSPA.Code != http.StatusOK || !strings.Contains(recSPA.Body.String(), "ACtrls") {
		t.Fatalf("expected 200 index.html for SPA route, got %d", recSPA.Code)
	}
	if recSPA.Header().Get("X-Frame-Options") != "DENY" || recSPA.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %+v", recSPA.Header())
	}
}
