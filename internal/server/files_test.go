package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestDownloadOverTheNetwork(t *testing.T) {
	google := fakegoogle.New()
	id := google.AddFile("report.csv", make([]byte, 90_000))
	handler, cookie := connected(t, google)
	server := httptest.NewServer(handler)
	defer server.Close()
	download := func() ([]byte, error) {
		r, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/accounts/account-1/files/"+id+"/content", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(cookie)
		resp, err := server.Client().Do(r)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		return io.ReadAll(resp.Body)
	}

	for _, size := range []int{200_000, 40_000} { // changed since the last sync
		google.Replace(id, make([]byte, size))
		if got, err := download(); err != nil || len(got) != size {
			t.Fatalf("got %d bytes, %v, want %d", len(got), err, size)
		}
	}
	google.CutDownloads()
	if got, err := download(); err == nil {
		t.Fatalf("a download cut off after %d bytes looked complete", len(got))
	}
}

func TestSearch(t *testing.T) {
	google := fakegoogle.New()
	trip := google.AddFolder("Trip", "")
	beach := google.AddFolder("Beach photos", trip)
	google.AddFileIn(beach, "ÉTÉ beach 1.jpg", nil)
	google.AddFile("100%.txt", nil)
	google.AddFile("cafe\u0301.txt", nil) // an accent as a Mac writes it
	google.AddFile("ΟΔΟΣ.txt", nil)
	google.AddFile("İstanbul.pdf", nil)
	old := google.AddFolder("Old", "")
	google.AddFileIn(old, "old beach.jpg", nil)
	handler, cookie := connected(t, google)
	google.Trash(old, true)
	wantSync(t, handler, cookie, "")

	for query, want := range map[string]string{
		"beach":        "Trip>Beach photos|Trip / Beach photos>ÉTÉ beach 1.jpg",
		" 1  été ":     "Trip / Beach photos>ÉTÉ beach 1.jpg",
		"%":            ">100%.txt",
		"caf\u00e9":    ">cafe\u0301.txt",
		"οδος":         ">ΟΔΟΣ.txt",
		"istanbul":     ">İstanbul.pdf",
		"_":            "",
		"beach nobody": "",
		"  ":           "",
	} {
		if got, more := search(t, handler, cookie, query); got != want || more {
			t.Errorf("%q = %q, more %v, want %q", query, got, more, want)
		}
	}
}

func TestSearchFindsTooMany(t *testing.T) {
	google := fakegoogle.New()
	for i := range 200 {
		google.AddFile(fmt.Sprintf("photo %d", i), nil)
	}
	handler, cookie := connected(t, google)
	if got, more := search(t, handler, cookie, "photo"); strings.Count(got, "|") != 199 || more {
		t.Fatalf("%d results, more %v", strings.Count(got, "|")+1, more)
	}
	google.AddFile("photo 200", nil)
	wantSync(t, handler, cookie, "")
	if got, more := search(t, handler, cookie, "photo"); strings.Count(got, "|") != 199 || !more {
		t.Fatalf("%d results, more %v", strings.Count(got, "|")+1, more)
	}
}

func search(t *testing.T, handler http.Handler, cookie *http.Cookie, query string) (found string, more bool) {
	t.Helper()
	var body struct {
		Files []struct{ Name, Location string }
		More  bool
	}
	resp := send(handler, "GET", "/api/search?q="+url.QueryEscape(query), "", cookie)
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("search: status %d, %v", resp.StatusCode, err)
	}
	var got []string
	for _, f := range body.Files {
		got = append(got, f.Location+">"+f.Name)
	}
	return strings.Join(got, "|"), body.More
}

func TestThumbnail(t *testing.T) {
	google := fakegoogle.New()
	photo := google.AddPicture("", "beach.png", []byte("picture"))
	notes := google.AddFile("notes.txt", []byte("text"))
	handler, cookie := connected(t, google)
	get := func(id string) *http.Response {
		return send(handler, "GET", "/api/accounts/account-1/files/"+id+"/thumbnail", "", cookie)
	}
	resp := get(photo)
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "picture" || resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("got %q with %v, %v", body, resp.Header, err)
	}
	wantStatus(t, get(notes), http.StatusNotFound)
	wantStatus(t, get("unknown"), http.StatusNotFound)
	wantStatus(t, send(handler, "GET", "/api/accounts/account-1/files/"+photo+"/thumbnail", "", nil), http.StatusUnauthorized)
}

func TestThumbnailNeverSendsTheLoginElsewhere(t *testing.T) {
	google := fakegoogle.New()
	photo := google.AddPicture("", "beach.png", []byte("picture"))
	handler, cookie := connected(t, google)
	asked := false
	stranger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked = true
		w.Header().Set("Content-Type", "image/png")
	}))
	defer stranger.Close()
	google.SetThumbnailLink(stranger.URL + "/x.png")
	wantStatus(t, send(handler, "GET", "/api/accounts/account-1/files/"+photo+"/thumbnail", "", cookie), http.StatusNotFound)
	if asked {
		t.Fatal("the Google login was sent to another server")
	}
}

func TestStuckThumbnailEnds(t *testing.T) {
	google := fakegoogle.New()
	photo := google.AddPicture("", "beach.png", []byte("picture"))
	handler, cookie := connected(t, google)
	google.StallThumbnails()
	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Fatal("half a picture looked complete")
		}
	}()
	send(handler, "GET", "/api/accounts/account-1/files/"+photo+"/thumbnail", "", cookie)
}
