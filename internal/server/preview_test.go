package server_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"trove/internal/fakegoogle"
)

func TestPreview(t *testing.T) {
	google := fakegoogle.New()
	video := google.AddTyped("", "a.mov", "video/quicktime", []byte("0123456789"))
	page := google.AddTyped("", "evil.html", "text/html", []byte("<script>"))
	drawing := google.AddTyped("", "evil.svg", "image/svg+xml", []byte("<svg>"))
	notes := google.AddTyped("", "notes.txt", "text/plain", []byte("<b>"))
	handler, cookie := connected(t, google)
	get := func(id, part string) *http.Response {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/accounts/account-1/files/"+id+"/preview", nil)
		r.AddCookie(cookie)
		r.Header.Set("Range", part)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result()
	}
	for _, test := range []struct {
		part         string
		status       int
		want, header string
	}{
		{"", 200, "0123456789", ""},
		{"bytes=0-", 206, "0123456789", "bytes 0-9/10"},
		{"bytes=2-4", 206, "234", "bytes 2-4/10"},
		{"bytes=8-99", 206, "89", "bytes 8-9/10"},
		{"bytes=-3", 200, "0123456789", ""},
		{"bytes=1-2,4-5", 200, "0123456789", ""},
	} {
		resp := get(video, test.part)
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != test.status || string(body) != test.want ||
			resp.Header.Get("Content-Range") != test.header || resp.Header.Get("Content-Type") != "video/mp4" {
			t.Errorf("%q: %d %q %v, %v", test.part, resp.StatusCode, body, resp.Header, err)
		}
	}
	wantStatus(t, get(video, "bytes=10-"), http.StatusRequestedRangeNotSatisfiable)
	wantStatus(t, get(page, ""), http.StatusConflict)
	wantStatus(t, get(drawing, ""), http.StatusConflict)
	wantStatus(t, get("unknown", ""), http.StatusNotFound)
	if got := get(notes, "").Header.Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Errorf("text is shown as %s", got)
	}
}
