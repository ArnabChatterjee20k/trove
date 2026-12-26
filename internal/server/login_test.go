package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"trove/internal/fakegoogle"
	"trove/internal/server"
	"trove/internal/storage/gdrive"
	"trove/internal/store"
)

const password = "correct-password"

type clock struct {
	now   time.Time
	later atomic.Int64 // added to now, also while something runs
}

func start(t *testing.T) (http.Handler, *clock) {
	t.Helper()
	return startAt(t, filepath.Join(t.TempDir(), "trove.db"), fakegoogle.New())
}

func startAt(t *testing.T, path string, fake http.Handler) (http.Handler, *clock) {
	t.Helper()
	return startWith(t, path, password, fake)
}

func startWith(t *testing.T, path, password string, fake http.Handler) (http.Handler, *clock) {
	t.Helper()
	data, err := store.Open(t.Context(), path, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = data.Close() })
	c := &clock{now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	google := httptest.NewServer(fake)
	t.Cleanup(google.Close)
	return server.New(server.Config{
		App: fstest.MapFS{
			"index.html":    {Data: []byte("the app")},
			"assets/app.js": {Data: []byte("code")},
		},
		Store: data, Password: password, Now: func() time.Time { return c.now.Add(time.Duration(c.later.Load())) },
		PublicURL:     &url.URL{Scheme: "http", Host: "example.com"},
		ThumbnailTime: time.Second,
		Background:    t.Context(),
		Wait:          func(context.Context, time.Duration) error { return nil },
		Google: gdrive.NewProvider(gdrive.ProviderConfig{
			ClientID: fakegoogle.ClientID, ClientSecret: fakegoogle.ClientSecret,
			RedirectURL: "http://example.com/api/google/callback", FakeURL: google.URL,
			Now: func() time.Time { return c.now.Add(time.Duration(c.later.Load())) }, Silence: 2 * time.Second,
			Wait: func(context.Context, time.Duration) error { return nil },
		}),
	}), c
}

func send(handler http.Handler, method, path, body string, cookie *http.Cookie) *http.Response {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w.Result()
}

func tryPassword(handler http.Handler, password string) *http.Response {
	return send(handler, "POST", "/api/login", `{"password":"`+password+`"}`, nil)
}

func login(t *testing.T, handler http.Handler) *http.Cookie {
	t.Helper()
	resp := tryPassword(handler, password)
	if resp.StatusCode != http.StatusNoContent || len(resp.Cookies()) != 1 {
		t.Fatalf("login: status %d, cookies %v", resp.StatusCode, resp.Cookies())
	}
	return resp.Cookies()[0]
}

func wantStatus(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("status = %d, want %d", resp.StatusCode, want)
	}
}

func TestLoginSurvivesRestartAndExpires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trove.db")
	first, _ := startAt(t, path, fakegoogle.New())
	cookie := login(t, first)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unsafe cookie: %v", cookie)
	}

	restarted, c := startAt(t, path, fakegoogle.New())
	wantStatus(t, send(restarted, "GET", "/api/session", "", cookie), http.StatusNoContent)
	wantStatus(t, send(restarted, "GET", "/api/unknown", "", cookie), http.StatusNotFound)
	c.now = c.now.Add(30 * 24 * time.Hour)
	wantStatus(t, send(restarted, "GET", "/api/session", "", cookie), http.StatusUnauthorized)
}

func TestNewPasswordEndsOldLogins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trove.db")
	before, _ := startWith(t, path, "old-password", fakegoogle.New())
	resp := tryPassword(before, "old-password")
	wantStatus(t, resp, http.StatusNoContent)
	after, _ := startWith(t, path, "new-password", fakegoogle.New())
	wantStatus(t, send(after, "GET", "/api/session", "", resp.Cookies()[0]), http.StatusUnauthorized)
}

func TestLogoutEndsTheLogin(t *testing.T) {
	handler, _ := start(t)
	cookie := login(t, handler)
	wantStatus(t, send(handler, "POST", "/api/logout", "", cookie), http.StatusNoContent)
	wantStatus(t, send(handler, "GET", "/api/session", "", cookie), http.StatusUnauthorized)
}

func TestWrongPasswordsAreLimited(t *testing.T) {
	handler, c := start(t)
	for range 10 {
		wantStatus(t, tryPassword(handler, "wrong"), http.StatusUnauthorized)
	}
	wantStatus(t, tryPassword(handler, password), http.StatusTooManyRequests)
	c.now = c.now.Add(time.Minute)
	wantStatus(t, tryPassword(handler, password), http.StatusNoContent)
}

func TestForgedCookie(t *testing.T) {
	handler, _ := start(t)
	forged := &http.Cookie{Name: "trove_session", Value: "guess"}
	wantStatus(t, send(handler, "GET", "/api/session", "", forged), http.StatusUnauthorized)
}

func TestOtherWebsitesCannotSendRequests(t *testing.T) {
	handler, _ := start(t)
	r := httptest.NewRequest("POST", "/api/logout", nil)
	r.Header.Set("Origin", "http://evil.example")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	wantStatus(t, w.Result(), http.StatusForbidden)
}
