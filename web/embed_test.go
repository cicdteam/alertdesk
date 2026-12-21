// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package web_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicdteam/alertdesk/web"
)

const (
	indexHTML = "<!doctype html><title>alertdesk</title>"
	appJS     = "console.log(1)"
	immutable = "public, max-age=31536000, immutable"
)

var built = fstest.MapFS{
	"index.html":    {Data: []byte(indexHTML)},
	"assets/app.js": {Data: []byte(appJS)},
}

func serve(h http.Handler, method, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

func TestDist(t *testing.T) {
	if _, err := fs.Stat(web.Dist(), ".keep"); err != nil {
		t.Errorf("Stat(Dist(), .keep) = %v, want the dist directory as the root", err)
	}
}

func TestHandlerServesFiles(t *testing.T) {
	tests := []struct {
		method, target string
		wantBody       string
		wantCache      string
	}{
		{method: "GET", target: "/assets/app.js", wantBody: appJS, wantCache: immutable},
		{method: "HEAD", target: "/assets/app.js", wantBody: "", wantCache: immutable},
		{method: "GET", target: "/", wantBody: indexHTML, wantCache: "no-cache"},
		{method: "GET", target: "/index.html", wantBody: indexHTML, wantCache: "no-cache"},
	}
	h := web.Handler(built)
	for _, tc := range tests {
		w := serve(h, tc.method, tc.target)
		if w.Code != http.StatusOK {
			t.Errorf("%s %s = %d, want 200", tc.method, tc.target, w.Code)
		}
		if got := w.Body.String(); got != tc.wantBody {
			t.Errorf("%s %s body = %q, want %q", tc.method, tc.target, got, tc.wantBody)
		}
		if got := w.Header().Get("Cache-Control"); got != tc.wantCache {
			t.Errorf("%s %s Cache-Control = %q, want %q", tc.method, tc.target, got, tc.wantCache)
		}
	}
}

func TestHandlerFallback(t *testing.T) {
	h := web.Handler(built)
	for _, target := range []string{"/a/123", "/f/src/abc", "/assets/"} {
		w := serve(h, "GET", target)
		if w.Code != http.StatusOK || w.Body.String() != indexHTML {
			t.Errorf("GET %s = %d %q, want 200 with index.html", target, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q, want no-cache", target, got)
		}
	}
	for _, target := range []string{"/api/", "/api/v1/nope", "/api/v2/x"} {
		if w := serve(h, "GET", target); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (never the app)", target, w.Code)
		}
	}
}

func TestHandlerMissingAsset(t *testing.T) {
	// A hashed file gone after a redeploy must not come back as HTML.
	for _, target := range []string{"/assets/gone.js", "/assets/old/app.css"} {
		w := serve(web.Handler(built), "GET", target)
		if w.Code != http.StatusNotFound || w.Body.String() == indexHTML {
			t.Errorf("GET %s = %d %q, want 404 that is not the app", target, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
			t.Errorf("GET %s Content-Type = %q, want text/plain", target, got)
		}
		if got := w.Header().Get("Cache-Control"); got == immutable {
			t.Errorf("GET %s Cache-Control = %q, want not immutable", target, got)
		}
	}
}

func TestHandlerNotBuilt(t *testing.T) {
	for _, fsys := range []fs.FS{fstest.MapFS{}, fstest.MapFS{".keep": {}}} {
		w := serve(web.Handler(fsys), "GET", "/")
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("GET / without index.html = %d, want 503", w.Code)
		}
		if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
			t.Errorf("Content-Type = %q, want text/plain", got)
		}
		if got, want := strings.TrimSpace(w.Body.String()), "UI is not built: run make web"; got != want {
			t.Errorf("body = %q, want %q", got, want)
		}
	}
}

func TestHandlerMethods(t *testing.T) {
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		w := serve(web.Handler(built), method, "/")
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s / = %d, want 405", method, w.Code)
		}
		if got := w.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s / Allow = %q, want %q", method, got, "GET, HEAD")
		}
	}
}
