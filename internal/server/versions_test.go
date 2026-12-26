package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"trove/internal/fakegoogle"
)

func TestVersions(t *testing.T) {
	google := fakegoogle.New()
	id := google.AddFile("notes.txt", []byte("one"))
	google.Replace(id, []byte("second"))
	google.Replace(id, []byte("the third"))
	handler, cookie := connected(t, google)
	path := "/api/accounts/account-1/files/" + id + "/versions"
	resp := send(handler, "GET", path, "", cookie)
	var answer struct {
		Versions []struct {
			ID   string
			Size int
			Kept bool
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil || len(answer.Versions) != 2 {
		t.Fatalf("%+v, %v", answer, err)
	}
	for i, want := range []struct{ content, name string }{
		{"second", "notes (2020-01-01 01.00).txt"},
		{"one", "notes (2020-01-01 00.00).txt"},
	} {
		v := answer.Versions[i]
		resp := send(handler, "GET", path+"/"+v.ID, "", cookie)
		body, err := io.ReadAll(resp.Body)
		if err != nil || string(body) != want.content || v.Size != len(want.content) || v.Kept ||
			resp.Header.Get("Content-Disposition") != `attachment; filename="`+want.name+`"` {
			t.Errorf("version %d: %+v %q %v, %v", i, v, body, resp.Header, err)
		}
	}
	wantStatus(t, send(handler, "GET", path+"/unknown", "", cookie), http.StatusNotFound)
	wantStatus(t, send(handler, "GET", "/api/accounts/account-1/files/unknown/versions", "", cookie), http.StatusNotFound)
}

func (b browser) upload(folder, name, content string, modified int) {
	b.t.Helper()
	p := b.call("POST", "/api/uploads", fmt.Sprintf(`{"accountId":"account-1","folderId":%q,"name":%q,"size":%d,"modified":%d}`, folder, name, len(content), modified))
	if !p.Done {
		p = b.piece(p.ID, 0, content)
	}
	if !p.Done {
		b.t.Fatalf("upload: %+v", p)
	}
}

func TestChangedUploadKeepsTheOlderVersion(t *testing.T) {
	const minute = 60_000
	b, google := openBrowser(t)
	trip := google.AddFolder("Trip", "")
	wantSync(t, b.handler, b.cookie, "")
	in := "?account=account-1&folder=" + trip
	b.upload(trip, "a.txt", "one", 1*minute)
	b.upload(trip, "a.txt", "two", 2*minute)
	b.upload(trip, "a.txt", "three", 3*minute)
	for range 2 { // at once, and after a sync
		b.wantList(in, "Trip/ Older versions a.txt")
		wantSync(t, b.handler, b.cookie, "")
	}
	b.upload(trip, "a.txt", "three", 3*minute) // unchanged
	b.wantList(in, "Trip/ Older versions a.txt")

	var list struct {
		Files    []struct{ ID, Name string }
		Versions []struct{ FileID string }
	}
	get := func(path string) string {
		body, err := io.ReadAll(send(b.handler, "GET", path, "", b.cookie).Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if err := json.Unmarshal([]byte(get("/api/files"+in)), &list); err != nil {
		t.Fatal(err)
	}
	files := "/api/accounts/account-1/files/"
	if got := get(files + list.Files[1].ID + "/content"); got != "three" {
		t.Errorf("current = %q", got)
	}
	if err := json.Unmarshal([]byte(get(files+list.Files[1].ID+"/versions")), &list); err != nil || len(list.Versions) != 2 {
		t.Fatalf("versions = %+v, %v", list.Versions, err)
	}
	for i, want := range []string{"two", "one"} {
		if got := get(files + list.Versions[i].FileID + "/content"); got != want {
			t.Errorf("version %d = %q, want %q", i, got, want)
		}
	}
	for _, id := range google.IDs() {
		if google.InTrash(id) {
			t.Errorf("%s is in the trash", id)
		}
	}
}

func TestUnclearVersionsAreLeftAlone(t *testing.T) {
	const minute = 60_000
	b, google := openBrowser(t)
	b.upload("", "older.txt", "new", 9*minute)
	b.upload("", "older.txt", "old", 1*minute) // from an old disk
	google.AddFile("two.txt", []byte("a"))
	google.AddFile("two.txt", []byte("b"))
	wantSync(t, b.handler, b.cookie, "")
	b.upload("", "two.txt", "c", 1_900_000_000_000)
	wantFolder(t, b.handler, b.cookie, "", "older.txt older.txt two.txt two.txt two.txt")
}

func TestChangedUploadGoesWhereTheFileIs(t *testing.T) {
	b, accounts := openThree(t)
	accounts[1].AddFile("plan.txt", []byte("old"))
	accounts[0].Limit, accounts[1].Limit, accounts[2].Limit = 1<<40, 1<<20, 1<<40
	wantSync(t, b.handler, b.cookie, "")
	id := b.start("plan.txt", 3).ID
	b.want(b.piece(id, 0, "new"), progress{Received: 3, Done: true})
	if n := len(accounts[1].IDs()); n != 3 { // both versions and the folder
		t.Fatalf("%d files in the account that had it, want 3", n)
	}
}

func TestOlderVersionsInOtherAccountsAreUnclear(t *testing.T) {
	const minute = 60_000
	b, accounts := openThree(t)
	upload := func(account, content string, modified int) {
		t.Helper()
		id := b.call("POST", "/api/uploads", fmt.Sprintf(`{"accountId":%q,"name":"plan.txt","size":%d,"modified":%d}`, account, len(content), modified)).ID
		b.want(b.piece(id, 0, content), progress{Received: int64(len(content)), Done: true})
	}
	upload("account-1", "one", 1*minute)
	upload("account-2", "two", 2*minute) // the older one is in another account
	upload("account-1", "three", 3*minute)
	wantFolder(t, b.handler, b.cookie, "", "plan.txt plan.txt plan.txt")
	for i, want := range []int{2, 1, 0} {
		if got := len(accounts[i].IDs()); got != want {
			t.Errorf("account %d has %d files, want %d", i+1, got, want)
		}
	}
}

func TestLostAnswerWhileSettingAside(t *testing.T) {
	const minute = 60_000
	b, google := openBrowser(t)
	trip := google.AddFolder("Trip", "")
	google.AddFolder(olderFolder, trip)
	google.AddFileIn(trip, "a.txt", []byte("one"))
	wantSync(t, b.handler, b.cookie, "")
	google.DropMove()
	b.upload(trip, "a.txt", "two", 1_900_000_000_000+minute)
	b.wantList("?account=account-1&folder="+trip, "Trip/ Older versions a.txt")
}

const olderFolder = "Older versions"
