package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"trove/internal/fakegoogle"
)

// connected returns a server with one synced account.
func connected(t *testing.T, google *fakegoogle.Google) (http.Handler, *http.Cookie) {
	t.Helper()
	handler, _ := startAt(t, filepath.Join(t.TempDir(), "trove.db"), google)
	cookie := login(t, handler)
	finish(t, handler, signIn(t, handler, cookie), cookie, "connected")
	wantSync(t, handler, cookie, "")
	return handler, cookie
}

func wantSync(t *testing.T, handler http.Handler, cookie *http.Cookie, problem string) {
	t.Helper()
	var body struct{ Problems []string }
	resp := send(handler, "POST", "/api/sync", "", cookie)
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("sync: status %d, %v", resp.StatusCode, err)
	}
	if got := strings.Join(body.Problems, " "); (problem == "") != (got == "") || !strings.Contains(got, problem) {
		t.Fatalf("problems = %q, want %q", got, problem)
	}
}

func wantFolder(t *testing.T, handler http.Handler, cookie *http.Cookie, query, want string) {
	t.Helper()
	var body struct{ Path, Files []struct{ Name string } }
	resp := send(handler, "GET", "/api/files"+query, "", cookie)
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("files: status %d, %v", resp.StatusCode, err)
	}
	var got []string
	for _, p := range body.Path {
		got = append(got, p.Name+"/")
	}
	for _, f := range body.Files {
		got = append(got, f.Name)
	}
	if strings.Join(got, " ") != want {
		t.Fatalf("%s = %q, want %q", query, got, want)
	}
}

func TestBrowse(t *testing.T) {
	google := fakegoogle.New()
	google.AddFile("b.txt", nil)
	google.AddFile("A.txt", nil)
	trip := google.AddFolder("Trip", "")
	day := google.AddFolder("Day1", trip)
	google.AddFileIn(day, "beach.jpg", nil)
	handler, cookie := connected(t, google)

	wantFolder(t, handler, cookie, "", "Trip A.txt b.txt")
	wantFolder(t, handler, cookie, "?account=account-1&folder="+day, "Trip/ Day1/ beach.jpg")
	google.Trash(trip, true)
	wantSync(t, handler, cookie, "")
	wantStatus(t, send(handler, "GET", "/api/files?account=account-1&folder="+day, "", cookie), http.StatusNotFound)

	google.SignOut()
	google.ExpireAccess()
	wantSync(t, handler, cookie, "Connect it again")
	wantFolder(t, handler, cookie, "", "A.txt b.txt") // the list still works
}

func TestDownload(t *testing.T) {
	google := fakegoogle.New()
	page := google.AddFile("résumé \"1\".html", []byte("<script>"))
	doc := google.AddDoc("Doc", "https://docs.google.com/x")
	handler, cookie := connected(t, google)
	download := func(id string) *http.Response {
		return send(handler, "GET", "/api/accounts/account-1/files/"+id+"/content", "", cookie)
	}

	resp := download(page)
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "<script>" || resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("got %q as %s, %v", body, resp.Header.Get("Content-Type"), err)
	}
	if got := resp.Header.Get("Content-Disposition"); got != "attachment; filename*=utf-8''r%C3%A9sum%C3%A9%20%221%22.html" {
		t.Fatalf("Content-Disposition = %s", got)
	}
	wantStatus(t, download(doc), http.StatusConflict)
	wantStatus(t, download("unknown"), http.StatusNotFound)
	wantStatus(t, send(handler, "GET", "/api/accounts/other/files/"+page+"/content", "", cookie), http.StatusNotFound)
}

func TestShortDownloadFails(t *testing.T) {
	google := fakegoogle.New()
	id := google.AddFile("a.bin", make([]byte, 100))
	handler, cookie := connected(t, google)
	google.Truncate(id, 40)
	server := httptest.NewServer(handler)
	defer server.Close()

	r, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/accounts/account-1/files/"+id+"/content", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(cookie)
	resp, err := server.Client().Do(r)
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("a download that stopped early looked complete")
	}
}
