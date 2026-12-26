package server_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"trove/internal/fakegoogle"
)

// signIn walks through Google and returns the address Google sends the browser to.
func signIn(t *testing.T, handler http.Handler, cookie *http.Cookie) string {
	t.Helper()
	resp := send(handler, "POST", "/api/google/connect", "", cookie)
	var body struct{ URL string }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("connect: status %d, %v", resp.StatusCode, err)
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	google, err := noRedirect.Get(body.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = google.Body.Close()
	return strings.TrimPrefix(google.Header.Get("Location"), "http://example.com")
}

func finish(t *testing.T, handler http.Handler, callback string, cookie *http.Cookie, want string) {
	t.Helper()
	resp := send(handler, "GET", callback, "", cookie)
	if got := resp.Header.Get("Location"); got != "/accounts?google="+want {
		t.Fatalf("status %d to %q, want %q", resp.StatusCode, got, want)
	}
}

type account struct {
	Email, Problem string
	Used, Limit    int64
}

func accounts(t *testing.T, handler http.Handler, cookie *http.Cookie) []account {
	t.Helper()
	var body struct{ Accounts []account }
	if err := json.NewDecoder(send(handler, "GET", "/api/accounts", "", cookie).Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Accounts
}

func TestConnectedAccountSurvivesRestart(t *testing.T) {
	path, google := filepath.Join(t.TempDir(), "trove.db"), fakegoogle.New()
	google.AddFile("a", make([]byte, 100))
	handler, _ := startAt(t, path, google)
	cookie := login(t, handler)
	finish(t, handler, signIn(t, handler, cookie), cookie, "connected")
	finish(t, handler, signIn(t, handler, cookie), cookie, "connected") // again: still one account

	handler, c := startAt(t, path, google)
	want := account{Email: fakegoogle.Email, Used: 100, Limit: 15 << 30}
	if got := accounts(t, handler, cookie); len(got) != 1 || got[0] != want {
		t.Fatalf("accounts = %+v, want %+v", got, want)
	}

	google.SignOut()
	c.now = c.now.Add(time.Hour)
	if got := accounts(t, handler, cookie); len(got) != 1 || got[0].Problem != "reconnect" {
		t.Fatalf("after signing out: %+v", got)
	}

	wantStatus(t, send(handler, "DELETE", "/api/accounts/account-1", "", cookie), http.StatusNoContent)
	if got := accounts(t, handler, cookie); len(got) != 0 {
		t.Fatalf("after disconnecting: %+v", got)
	}
}

func TestCallbackIsRefused(t *testing.T) {
	handler, c := start(t)
	mine, other := login(t, handler), login(t, handler)

	finish(t, handler, "/api/google/callback?code=x&state=forged", mine, "expired")
	callback := signIn(t, handler, mine)
	finish(t, handler, callback, other, "expired") // another login can't finish or cancel it
	finish(t, handler, callback, mine, "connected")
	finish(t, handler, callback, mine, "expired") // used before

	callback = signIn(t, handler, mine)
	c.now = c.now.Add(15 * time.Minute)
	finish(t, handler, callback, mine, "expired")
	wantStatus(t, send(handler, "GET", callback, "", nil), http.StatusUnauthorized)
}

func TestConnectOnlyAtThePublicAddress(t *testing.T) {
	handler, _ := start(t)
	resp := send(handler, "POST", "http://192.168.1.5:8080/api/google/connect", "", login(t, handler))
	wantStatus(t, resp, http.StatusConflict)
}
