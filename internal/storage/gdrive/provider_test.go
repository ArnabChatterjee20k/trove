package gdrive_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"trove/internal/fakegoogle"
	"trove/internal/storage"
	"trove/internal/storage/gdrive"
)

func TestSignInAndTokens(t *testing.T) {
	google := fakegoogle.New()
	server := httptest.NewServer(google)
	t.Cleanup(server.Close)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	provider := gdrive.NewProvider(gdrive.ProviderConfig{
		ClientID: fakegoogle.ClientID, ClientSecret: fakegoogle.ClientSecret,
		RedirectURL: "http://localhost/callback", FakeURL: server.URL,
		Now: func() time.Time { return now },
	})

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(provider.SignInURL("the-state", "the-verifier"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || back.Query().Get("state") != "the-state" {
		t.Fatalf("returned to %v, %v", back, err)
	}
	code := back.Query().Get("code")

	if _, _, err = provider.Connect(t.Context(), code, "wrong-verifier"); !errors.Is(err, storage.ErrUnauthorized) {
		t.Fatalf("wrong verifier: err = %v", err)
	}
	account, secret, err := provider.Connect(t.Context(), code, "the-verifier")
	if err != nil || account.Email != fakegoogle.Email || secret != fakegoogle.RefreshToken {
		t.Fatalf("connect = %+v, %v", account, err)
	}

	drive := provider.Open(secret)
	space := func() error { _, err := drive.Space(t.Context()); return err }
	for range 3 {
		if err := space(); err != nil {
			t.Fatal(err)
		}
	}
	if n := google.Refreshes(); n != 1 {
		t.Fatalf("%d refreshes for 3 requests, want 1", n)
	}
	now = now.Add(time.Hour)
	if err := space(); err != nil || google.Refreshes() != 2 {
		t.Fatalf("after an hour: %v, %d refreshes, want 2", err, google.Refreshes())
	}
	// After the computer slept, the clock can say the token is still good.
	google.ExpireAccess()
	if err := space(); err != nil || google.Refreshes() != 3 {
		t.Fatalf("after Google refused the token: %v, %d refreshes, want 3", err, google.Refreshes())
	}
	google.SignOut()
	now = now.Add(time.Hour)
	if err := space(); !errors.Is(err, storage.ErrUnauthorized) {
		t.Fatalf("after signing out: err = %v, want ErrUnauthorized", err)
	}
}
