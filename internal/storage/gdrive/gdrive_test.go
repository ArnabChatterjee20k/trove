package gdrive_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"trove/internal/fakegoogle"
	"trove/internal/storage"
	"trove/internal/storage/gdrive"
	"trove/internal/storage/storagetest"
)

func connect(t *testing.T, token string) (*gdrive.Drive, *fakegoogle.Google) {
	t.Helper()
	google := fakegoogle.New()
	server := httptest.NewServer(google)
	t.Cleanup(server.Close)
	source := func(context.Context, string) (string, error) { return token, nil }
	drive := gdrive.New(server.URL, server.Client(), source)
	drive.Wait = func(context.Context, time.Duration) error { return nil }
	return drive, google
}

func TestAdapter(t *testing.T) {
	storagetest.Run(t, func(t *testing.T) storage.Adapter {
		drive, _ := connect(t, fakegoogle.Token)
		return drive
	})
}

func TestListReadsEveryPage(t *testing.T) {
	drive, google := connect(t, fakegoogle.Token)
	google.PageSize = 2
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		google.AddFile(name, []byte(name))
	}
	var names []string
	pages := 0
	for token := ""; ; {
		page, err := drive.List(t.Context(), token)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, f := range page.Files {
			names = append(names, f.Name)
		}
		if token = page.Next; token == "" {
			break
		}
	}
	if got := strings.Join(names, ""); got != "abcde" || pages != 3 {
		t.Fatalf("names = %q in %d pages, want abcde in 3", got, pages)
	}
}

func TestErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		reason string
		want   error
	}{
		{"rate limit", http.StatusForbidden, "userRateLimitExceeded", storage.ErrRateLimited},
		{"too many requests", http.StatusTooManyRequests, "", storage.ErrRateLimited},
		{"flagged file", http.StatusForbidden, "cannotDownloadAbusiveFile", storage.ErrRefused},
		{"full", http.StatusForbidden, "storageQuotaExceeded", storage.ErrFull},
	} {
		t.Run(tt.name, func(t *testing.T) {
			drive, google := connect(t, fakegoogle.Token)
			google.FailNext(5, tt.status, tt.reason)
			if _, err := drive.Space(t.Context()); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestWrongToken(t *testing.T) {
	drive, _ := connect(t, "wrong")
	if _, err := drive.Space(t.Context()); !errors.Is(err, storage.ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
}

func TestUploadToFullAccount(t *testing.T) {
	drive, google := connect(t, fakegoogle.Token)
	google.Limit = 10
	_, err := drive.StartUpload(t.Context(), storage.NewFile{Name: "big", Size: 11})
	if !errors.Is(err, storage.ErrFull) {
		t.Fatalf("err = %v, want ErrFull", err)
	}
}

func TestExpiredSession(t *testing.T) {
	drive, google := connect(t, fakegoogle.Token)
	session, err := drive.StartUpload(t.Context(), storage.NewFile{Name: "late", Size: 5})
	if err != nil {
		t.Fatal(err)
	}
	google.ExpireUploads()
	_, err = drive.UploadPiece(t.Context(), session, 0, 5, []byte("hello"))
	if !errors.Is(err, storage.ErrSessionExpired) {
		t.Fatalf("err = %v, want ErrSessionExpired", err)
	}
}

func TestNetworkErrorHidesSession(t *testing.T) {
	source := func(context.Context, string) (string, error) { return "t", nil }
	client := &http.Client{Transport: brokenNetwork{}}
	drive := gdrive.New("https://drive.invalid", client, source)
	_, err := drive.UploadPiece(t.Context(), "https://drive.invalid/?upload_id=secret", 0, 1, []byte("x"))
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v, want an error without the session", err)
	}
}

type brokenNetwork struct{}

func (brokenNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection lost")
}

func TestBusyGoogleIsRetried(t *testing.T) {
	drive, google := connect(t, fakegoogle.Token)
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		google.FailNext(4, status, "")
		if _, err := drive.Space(t.Context()); err != nil {
			t.Fatalf("status %d: %v", status, err)
		}
	}
}

func TestLostAnswerMakesOneFolder(t *testing.T) {
	drive, google := connect(t, fakegoogle.Token)
	google.DropCreate()
	folder, err := drive.CreateFolder(t.Context(), "Trip", "")
	if err != nil {
		t.Fatal(err)
	}
	if ids := google.IDs(); len(ids) != 1 || ids[0] != folder.ID {
		t.Fatalf("folders = %v, want only %s", ids, folder.ID)
	}
}

// pictureAt is a Google whose thumbnail is at link. Asked there, it redirects.
type pictureAt struct {
	link, redirect string
	asked          []string
}

func (p *pictureAt) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "www.googleapis.com" {
		body, err := json.Marshal(map[string]string{"thumbnailLink": p.link})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, err
	}
	p.asked = append(p.asked, r.URL.String())
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}
	if p.redirect != "" && r.URL.String() == p.link {
		resp.StatusCode = http.StatusFound
		resp.Header.Set("Location", p.redirect)
	}
	return resp, nil
}

func TestTokenOnlyGoesToGoogle(t *testing.T) {
	const good = "https://lh3.googleusercontent.com/a"
	for _, test := range []struct {
		link, redirect string
		asked          int
	}{
		{good, "", 1},
		{good, "https://lh4.googleusercontent.com/b", 2},
		{good, "http://lh3.googleusercontent.com:8080/b", 1},
		{good, "https://evil.example/b", 1},
		{"http://lh3.googleusercontent.com/a", "", 0},
		{"https://lh3.googleusercontent.com:8443/a", "", 0},
		{"https://[::1%25.google.com]/a", "", 0},
		{"https://evil.example/.google.com", "", 0},
		{"https://evilgoogle.com/a", "", 0},
	} {
		google := &pictureAt{link: test.link, redirect: test.redirect}
		drive := gdrive.New(gdrive.DefaultBaseURL, &http.Client{Transport: google},
			func(context.Context, string) (string, error) { return "secret", nil })
		_, _, err := drive.Thumbnail(t.Context(), "x")
		if len(google.asked) != test.asked || (err == nil) != (test.asked == 1 && test.redirect == "" || test.asked == 2) {
			t.Errorf("%s to %s: asked %q, %v", test.link, test.redirect, google.asked, err)
		}
	}
}
