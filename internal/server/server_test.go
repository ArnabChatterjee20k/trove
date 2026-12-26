package server_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"memorylane/internal/server"
)

func TestRoutes(t *testing.T) {
	handler := server.New(fstest.MapFS{
		"index.html":    {Data: []byte("the app")},
		"assets/app.js": {Data: []byte("code")},
	})
	for _, tt := range []struct {
		path   string
		status int
		body   string
		cache  string
	}{
		{"/", 200, "the app", "no-cache"},
		{"/folder/photos", 200, "the app", "no-cache"},
		{"/assets/app.js", 200, "code", "public, max-age=31536000, immutable"},
		{"/assets/old.js", 404, "not found", ""},
		{"/api/health", 200, `{"status":"ok"}`, ""},
		{"/api/unknown", 404, "not found", ""},
	} {
		t.Run(tt.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", tt.path, nil))
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.body) {
				t.Fatalf("got %d %q", w.Code, w.Body.String())
			}
			if got := w.Header().Get("Cache-Control"); got != tt.cache {
				t.Fatalf("Cache-Control = %q, want %q", got, tt.cache)
			}
			if w.Header().Get("Content-Security-Policy") == "" {
				t.Fatal("no Content-Security-Policy")
			}
		})
	}
}
