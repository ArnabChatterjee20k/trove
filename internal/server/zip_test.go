package server_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"trove/internal/fakegoogle"
	"trove/internal/store"
)

func TestDownloadFolder(t *testing.T) {
	google := fakegoogle.New()
	trip := google.AddFolder("Trip", "")
	day := google.AddFolder("Day/1", trip)
	google.AddFolder("empty", trip)
	google.AddFileIn(day, "é.txt", []byte("one"))
	google.AddFileIn(day, "a.txt", []byte("two"))
	google.AddFileIn(day, "A.txt", []byte("three"))
	google.AddFileIn(day, "..", []byte("four"))
	gone := google.AddFileIn(trip, "gone.txt", []byte("five"))
	google.Move(google.AddDoc("Plan", "https://docs.google.com/x"), trip)
	big := google.AddFileIn(trip, "video.mp4", []byte(text(300_000)))
	handler, cookie := connected(t, google)
	server := httptest.NewServer(handler)
	defer server.Close()
	get := func(id string) (*http.Response, []byte, error) {
		r, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/accounts/account-1/files/"+id+"/zip", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(cookie)
		resp, err := server.Client().Do(r)
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		return resp, body, err
	}

	google.Delete(gone)
	google.CutNext(big)
	resp, body, err := get(trip)
	if err != nil || resp.Header.Get("Content-Disposition") != "attachment; filename=Trip.zip" {
		t.Fatalf("%v, %v", resp.Header, err)
	}
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"Day_1/": "", "Day_1/_": "four", "Day_1/A.txt": "three", "Day_1/a (2).txt": "two", "Day_1/é.txt": "one",
		"empty/": "", "video.mp4": text(300_000),
		"Not included.txt": "Plan: only exists online, at https://docs.google.com/x\r\ngone.txt: was deleted in the meantime\r\n",
	}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r) // also checks the checksum in the ZIP
		content, ok := want[f.Name]
		if err != nil || !ok || string(got) != content {
			t.Errorf("%s has %d bytes %.80q, %v", f.Name, len(got), got, err)
		}
		delete(want, f.Name)
	}
	if len(want) > 0 {
		t.Errorf("missing: %v", slices.Collect(func(yield func(string) bool) {
			for name := range want {
				if !yield(name) {
					return
				}
			}
		}))
	}

	if resp, _, err := get(big); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("a file as a ZIP: %v, %v", resp, err)
	}
	google.CutDownloads()
	if _, body, err := get(trip); err == nil {
		t.Errorf("a broken ZIP of %d bytes looked complete", len(body))
	}
	google.SignOut()
	google.ExpireAccess()
	if resp, _, err := get(trip); err != nil || resp.StatusCode != http.StatusConflict {
		t.Errorf("signed out: %v, %v", resp, err)
	}
}

func TestFileInFolderChangesDuringTheDownload(t *testing.T) {
	google := fakegoogle.New()
	trip := google.AddFolder("Trip", "")
	big := google.AddFileIn(trip, "video.mp4", []byte(text(300_000)))
	handler, cookie := connected(t, google)
	google.Replace(big, bytes.Repeat([]byte("x"), 300_000)) // the list has the old checksum
	google.CutNext(big)
	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Fatal("parts of different files looked like one")
		}
	}()
	send(handler, "GET", "/api/accounts/account-1/files/"+trip+"/zip", "", cookie)
}

func TestNamesInAZip(t *testing.T) {
	google := fakegoogle.New()
	trip := google.AddFolder("Trip", "")
	long := strings.Repeat("\u0939", 100)
	for _, name := range []string{"caf\u00e9.txt", "cafe\u0301.txt", "CON", "aux.txt", long + ".jpg", long + "x.jpg", strings.Repeat(".", 210) + ".averyveryverylongextension", "aux" + strings.Repeat(" ", 200) + "._", ".env", ".env", "a.txt", "a.txt", "a.txt", "a (2).txt"} {
		google.AddFileIn(trip, name, []byte("x"))
	}
	google.AddFolder("A.txt", trip)
	handler, cookie := connected(t, google)
	google.FailOpen("aux.txt", "cannotDownloadAbusiveFile")
	resp := send(handler, "GET", "/api/accounts/account-1/files/"+trip+"/zip", "", cookie)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range z.File {
		name := store.SimpleName(strings.TrimSuffix(f.Name, "/"))
		if seen[name] || len(f.Name) > 255 {
			t.Errorf("%q is taken or too long", f.Name)
		}
		seen[name] = true
	}
	for _, name := range []string{"_", "_aux._", "_con", "a.txt", "a (2).txt", "a (3).txt", ".env", ".env (2)", "not included.txt"} {
		if !seen[name] {
			t.Errorf("no %s in %v", name, seen)
		}
	}
	if len(seen) != 15 { // without aux.txt, with the note
		t.Errorf("%d names: %v", len(seen), seen)
	}
}
