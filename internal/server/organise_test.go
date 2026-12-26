package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"trove/internal/fakegoogle"
)

func (b browser) do(method, path, body string, want int) {
	b.t.Helper()
	wantStatus(b.t, send(b.handler, method, "/api/accounts/account-1/files/"+path, body, b.cookie), want)
}

func (b browser) wantTrash(want string) {
	b.t.Helper()
	var body struct {
		Files    []struct{ Name string }
		Problems []string
	}
	resp := send(b.handler, "GET", "/api/trash", "", b.cookie)
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusOK {
		b.t.Fatalf("trash: status %d, %v", resp.StatusCode, err)
	}
	var got []string
	for _, f := range body.Files {
		got = append(got, f.Name)
	}
	if strings.Join(got, " ") != want || body.Files == nil {
		b.t.Fatalf("trash = %q, want %q", got, want)
	}
}

// openTree has Trip/Day/beach.jpg and notes.txt.
func openTree(t *testing.T) (b browser, google *fakegoogle.Google, trip, day, beach, notes string) {
	t.Helper()
	google = fakegoogle.New()
	trip = google.AddFolder("Trip", "")
	day = google.AddFolder("Day", trip)
	beach = google.AddFileIn(day, "beach.jpg", []byte("sand"))
	notes = google.AddFile("notes.txt", []byte("milk"))
	handler, cookie := connected(t, google)
	return browser{t, handler, cookie}, google, trip, day, beach, notes
}

func (b browser) wantList(query, want string) {
	b.t.Helper()
	wantFolder(b.t, b.handler, b.cookie, query, want) // at once
	wantSync(b.t, b.handler, b.cookie, "")
	wantFolder(b.t, b.handler, b.cookie, query, want) // and as Google sees it
}

func TestRename(t *testing.T) {
	b, _, trip, _, _, notes := openTree(t)
	b.do("PATCH", notes, `{"name":"list.txt"}`, http.StatusNoContent)
	b.do("PATCH", trip, `{"name":"Goa"}`, http.StatusNoContent)
	b.wantList("", "Goa list.txt")
	b.wantList("?account=account-1&folder="+trip, "Goa/ Day")
	for _, body := range []string{`{}`, `{"name":""}`, `{"name":"a","parentId":""}`, `x`} {
		b.do("PATCH", notes, body, http.StatusBadRequest)
	}
	b.do("PATCH", "gone", `{"name":"a"}`, http.StatusNotFound)
}

func TestRenamedFileIsStillUnchanged(t *testing.T) {
	b, google := openBrowser(t)
	b.want(b.piece(b.start("a.txt", 5).ID, 0, "hello"), progress{Received: 5, Done: true})
	b.do("PATCH", google.IDs()[0], `{"name":"b.txt"}`, http.StatusNoContent)
	b.want(b.start("b.txt", 5), progress{Received: 5, Done: true, Unchanged: true})
}

func TestMove(t *testing.T) {
	b, google, trip, day, beach, notes := openTree(t)
	b.do("PATCH", notes, `{"parentId":"`+day+`"}`, http.StatusNoContent)
	b.wantList("?account=account-1&folder="+day, "Trip/ Day/ beach.jpg notes.txt")
	b.do("PATCH", day, `{"parentId":""}`, http.StatusNoContent)
	b.wantList("?account=account-1&folder="+day, "Day/ beach.jpg notes.txt")
	b.wantList("", "Day Trip")

	b.do("PATCH", trip, `{"parentId":"`+day+`"}`, http.StatusNoContent)
	b.do("PATCH", day, `{"parentId":"`+trip+`"}`, http.StatusBadRequest) // it is inside
	b.do("PATCH", day, `{"parentId":"`+day+`"}`, http.StatusBadRequest)
	b.do("PATCH", notes, `{"parentId":"`+beach+`"}`, http.StatusNotFound) // not a folder
	google.Trash(day, true)
	b.do("PATCH", notes, `{"parentId":"`+trip+`"}`, http.StatusNotFound) // in the trash
}

func TestTrashAndRestore(t *testing.T) {
	b, _, trip, day, beach, notes := openTree(t)
	b.do("DELETE", notes, "", http.StatusNoContent)
	b.do("DELETE", beach, "", http.StatusNoContent)
	b.do("DELETE", trip, "", http.StatusNoContent)
	b.do("DELETE", trip, "", http.StatusNoContent) // twice is fine
	b.wantList("", "")
	if found, _ := search(t, b.handler, b.cookie, "day"); found != "" {
		t.Fatalf("found %q in the trash", found)
	}
	b.wantTrash("Trip beach.jpg notes.txt")

	b.do("POST", beach+"/restore", "", http.StatusConflict) // its folder is in the trash
	b.wantTrash("Trip beach.jpg notes.txt")
	b.do("POST", "gone/restore", "", http.StatusNotFound)
	b.do("POST", notes+"/restore", "", http.StatusNoContent)
	b.wantList("", "notes.txt")
	b.do("POST", trip+"/restore", "", http.StatusNoContent)
	wantFolder(t, b.handler, b.cookie, "", "Trip notes.txt") // at once
	wantSync(t, b.handler, b.cookie, "")
	b.wantList("?account=account-1&folder="+day, "Trip/ Day/")
	b.wantTrash("beach.jpg")
	b.do("POST", beach+"/restore", "", http.StatusNoContent)
	b.wantList("?account=account-1&folder="+day, "Trip/ Day/ beach.jpg")
}

func TestTrashOfSeveralAccounts(t *testing.T) {
	b, all := openThree(t)
	for i, g := range all {
		g.Trash(g.AddFile(string(rune('a'+i)), nil), true)
	}
	b.wantTrash("a b c")
	all[1].SignOut()
	b.wantTrash("a c")
}

func TestChangeARestoredFolder(t *testing.T) {
	for _, change := range []string{`{"name":"Goa"}`, `{"parentId":""}`} {
		t.Run(change, func(t *testing.T) {
			b, google, _, day, _, _ := openTree(t)
			b.do("DELETE", day, "", http.StatusNoContent)
			google.Trash(day, false) // on another device
			b.do("PATCH", day, change, http.StatusNoContent)
			wantSync(t, b.handler, b.cookie, "")
			if found, _ := search(t, b.handler, b.cookie, "beach"); found == "" {
				t.Fatal("the files in it are missing")
			}
		})
	}
}
