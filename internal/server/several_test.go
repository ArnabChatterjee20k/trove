package server_test

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"testing"

	"trove/internal/fakegoogle"
)

// openThree returns a browser with three connected accounts.
func openThree(t *testing.T) (browser, []*fakegoogle.Google) {
	t.Helper()
	google, all := fakegoogle.NewTogether("a@example.com", "b@example.com", "c@example.com")
	handler, _ := startAt(t, filepath.Join(t.TempDir(), "trove.db"), google)
	b := browser{t, handler, login(t, handler)}
	for range all {
		finish(t, handler, signIn(t, handler, b.cookie), b.cookie, "connected")
	}
	return b, all
}

func (b browser) startIn(account, name string, size int) progress {
	b.t.Helper()
	return b.call("POST", "/api/uploads", fmt.Sprintf(`{"accountId":%q,"name":%q,"size":%d,"modified":1600000000123}`, account, name, size))
}

func (b browser) wantContent(account, id, want string) {
	b.t.Helper()
	resp := send(b.handler, "GET", "/api/accounts/"+account+"/files/"+id+"/content", "", b.cookie)
	if got, err := io.ReadAll(resp.Body); err != nil || string(got) != want {
		b.t.Fatalf("%s: got %q, %v, want %q", account, got, err, want)
	}
}

func TestSeveralAccountsAreOneDrive(t *testing.T) {
	b, all := openThree(t)
	for i, name := range []string{"b.txt", "a.txt", "c.txt"} {
		id := all[i].AddFile(name, []byte(name))
		folder := all[i].AddFolder("Photos", "")
		all[i].AddFileIn(folder, "in "+name, nil)
		defer b.wantContent(fmt.Sprintf("account-%d", i+1), id, name)
	}
	wantSync(t, b.handler, b.cookie, "")
	wantFolder(t, b.handler, b.cookie, "", "Photos Photos Photos a.txt b.txt c.txt")
	wantFolder(t, b.handler, b.cookie, "?account=account-2&folder="+all[1].IDs()[1], "Photos/ in a.txt")
	if got, _ := search(t, b.handler, b.cookie, "in"); got != "Photos>in a.txt|Photos>in b.txt|Photos>in c.txt" {
		t.Fatalf("found %q", got)
	}
}

func TestUploadGoesWhereThereIsSpace(t *testing.T) {
	b, all := openThree(t)
	all[0].Limit, all[1].Limit, all[2].Limit = 100, 300, 200
	for i, want := range []int{1, 1, 2} { // 300, 210 and then 120 free against 200
		name := fmt.Sprint(i)
		p := b.start(name, 90)
		b.want(p, progress{})
		b.want(b.piece(p.ID, 0, text(90)), progress{Received: 90, Done: true})
		if ids := all[want].IDs(); len(ids) == 0 {
			t.Fatalf("file %d is not in account %d", i, want+1)
		}
	}
	if n := len(all[1].IDs()); n != 2 {
		t.Fatalf("account 2 has %d files, want 2", n)
	}
	b.want(b.start("too big", 211), progress{Status: http.StatusInsufficientStorage})
}

func TestUploadToAChosenAccount(t *testing.T) {
	b, all := openThree(t)
	first := b.startIn("account-3", "a.txt", 5)
	b.want(b.piece(first.ID, 0, "hello"), progress{Received: 5, Done: true})
	if len(all[2].IDs()) != 1 {
		t.Fatal("the file is not in the chosen account")
	}
	// The same file in another account is a second copy, not "unchanged".
	b.want(b.startIn("account-1", "a.txt", 5), progress{})
	b.want(b.startIn("account-3", "a.txt", 5), progress{Received: 5, Done: true, Unchanged: true})
	b.want(b.startIn("account-9", "a.txt", 5), progress{Status: http.StatusNotFound})
}

func TestOneAccountSignedOut(t *testing.T) {
	b, all := openThree(t)
	for i, g := range all {
		g.AddFile(fmt.Sprint(i+1), nil)
	}
	wantSync(t, b.handler, b.cookie, "")
	all[1].SignOut()
	all[0].AddFile("new", nil)
	wantSync(t, b.handler, b.cookie, "b@example.com")
	wantFolder(t, b.handler, b.cookie, "", "1 2 3 new")
	b.want(b.start("a.txt", 5), progress{}) // the others still take uploads
	if got := accounts(t, b.handler, b.cookie); len(got) != 3 || got[1].Problem != "reconnect" || got[0].Problem+got[2].Problem != "" {
		t.Fatalf("accounts = %+v", got)
	}

	wantStatus(t, send(b.handler, "DELETE", "/api/accounts/account-2", "", b.cookie), http.StatusNoContent)
	wantSync(t, b.handler, b.cookie, "")
	wantFolder(t, b.handler, b.cookie, "", "1 3 new")
}
