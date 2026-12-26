package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"trove/internal/fakegoogle"
)

type copyAnswer struct {
	Name, ToAccountID, Problem string
	CompleteAt                 *time.Time
	Copied, Left, Skipped      int
}

// copies waits until the run is over.
func (b browser) copies() []copyAnswer {
	b.t.Helper()
	for {
		var answer struct {
			Busy   bool
			Copies []copyAnswer
		}
		if err := json.NewDecoder(send(b.handler, "GET", "/api/copies", "", b.cookie).Body).Decode(&answer); err != nil {
			b.t.Fatal(err)
		}
		if !answer.Busy {
			return answer.Copies
		}
		time.Sleep(time.Millisecond)
	}
}

func (b browser) copyNow() {
	b.t.Helper()
	wantStatus(b.t, send(b.handler, "POST", "/api/copies", "", b.cookie), http.StatusAccepted)
}

func (b browser) wantCopied(copied, skipped int) {
	b.t.Helper()
	got := b.copies()
	if len(got) != 1 || got[0].Copied != copied || got[0].Skipped != skipped || got[0].Left != 0 || got[0].Problem != "" || got[0].CompleteAt == nil {
		b.t.Fatalf("copies = %+v, want %d copied, %d skipped", got, copied, skipped)
	}
}

// tree returns every path in an account with its content.
func (b browser) tree(account, folder string) map[string]string {
	b.t.Helper()
	found := map[string]string{}
	var list struct {
		Files []struct {
			ID, Name, AccountID string
			IsFolder            bool
		}
	}
	query := ""
	if folder != "" {
		query = "?account=" + account + "&folder=" + folder
	}
	if err := json.NewDecoder(send(b.handler, "GET", "/api/files"+query, "", b.cookie).Body).Decode(&list); err != nil {
		b.t.Fatal(err)
	}
	for _, f := range list.Files {
		if f.AccountID != account {
			continue
		}
		if f.IsFolder {
			for name, content := range b.tree(account, f.ID) {
				found[f.Name+"/"+name] = content
			}
			continue
		}
		body, err := io.ReadAll(send(b.handler, "GET", "/api/accounts/"+account+"/files/"+f.ID+"/content", "", b.cookie).Body)
		if err != nil {
			b.t.Fatal(err)
		}
		found[f.Name] = string(body)
	}
	return found
}

func (b browser) wantTree(account string, want map[string]string) {
	b.t.Helper()
	got := b.tree(account, "")
	for path, content := range want {
		if got[path] != content {
			b.t.Errorf("%s = %.40q, want %.40q", path, got[path], content)
		}
	}
	if len(got) != len(want) {
		names := []string{}
		for path := range got {
			names = append(names, path)
		}
		slices.Sort(names)
		b.t.Errorf("%d files, want %d: %s", len(got), len(want), strings.Join(names, ", "))
	}
}

func openCopy(t *testing.T) (b browser, from, to *fakegoogle.Google, trip, day string) {
	b, accounts := openThree(t)
	from, to = accounts[0], accounts[1]
	trip = from.AddFolder("Trip", "")
	day = from.AddFolder("Day 1", trip)
	return b, from, to, trip, day
}

func (b browser) keepCopy(folder string) {
	b.t.Helper()
	wantSync(b.t, b.handler, b.cookie, "")
	b.do("PUT", folder+"/copy", `{"toAccountId":"account-2"}`, http.StatusNoContent)
}

func TestSecondCopy(t *testing.T) {
	b, from, to, trip, day := openCopy(t)
	big := text(9<<20 + 5) // two pieces
	from.AddFileIn(day, "video.mp4", []byte(big))
	from.AddFileIn(day, "empty.txt", nil)
	notes := from.AddFileIn(trip, "notes.txt", []byte("one"))
	from.AddFileIn(trip, "same.txt", []byte("a"))
	from.AddFileIn(trip, "same.txt", []byte("b"))
	from.Move(from.AddDoc("Plan", "https://docs.google.com/x"), trip)
	from.AddFile("private.txt", []byte("not in the folder"))
	b.keepCopy(trip)
	b.wantCopied(5, 1)
	const in = "Copies from a@example.com/Trip/"
	want := map[string]string{
		in + "Day 1/video.mp4": big, in + "Day 1/empty.txt": "", in + "notes.txt": "one",
		in + "same.txt": "a", in + "same (2).txt": "b",
	}
	b.wantTree("account-2", want)

	// Again copies nothing.
	b.copyNow()
	b.wantCopied(0, 1)
	b.wantTree("account-2", want)

	// A change is copied and the previous content stays.
	from.Replace(notes, []byte("two"))
	b.copyNow()
	b.wantCopied(1, 1)
	want[in+"notes.txt"] = "two"
	want[in+"Older versions/notes (2020-01-01 00.00).txt"] = "one"
	b.wantTree("account-2", want)

	// What is deleted stays in the copy, also when the whole folder goes.
	from.Trash(day, true)
	b.copyNow()
	b.wantCopied(0, 1)
	b.wantTree("account-2", want)
	from.Trash(trip, true)
	b.copyNow()
	if got := b.copies(); got[0].Problem == "" || got[0].Name != "" {
		t.Errorf("without the folder: %+v", got)
	}
	b.wantTree("account-2", want)

	b.do("DELETE", trip+"/copy", "", http.StatusNoContent)
	if got := b.copies(); len(got) != 0 {
		t.Errorf("still copied: %+v", got)
	}
	b.wantTree("account-2", want)
	for _, id := range to.IDs() {
		if to.InTrash(id) {
			t.Errorf("%s of the copy is in the trash", id)
		}
	}
}

func TestSecondCopyOverABadConnection(t *testing.T) {
	for name, fault := range map[string]func(from, to *fakegoogle.Google, video string){
		"piece cut":      func(_, to *fakegoogle.Google, _ string) { to.DropAfter(step) },
		"piece late":     func(_, to *fakegoogle.Google, _ string) { to.DelayNext() },
		"rename lost":    func(_, to *fakegoogle.Google, _ string) { to.DropRename() },
		"reading cut":    func(from, _ *fakegoogle.Google, video string) { from.CutNext(video) },
		"reading stalls": func(from, _ *fakegoogle.Google, video string) { from.StallNext(video) },
		"reading busy":   func(from, _ *fakegoogle.Google, _ string) { from.FailNext(3, http.StatusServiceUnavailable, "") },
	} {
		t.Run(name, func(t *testing.T) {
			b, from, to, trip, _ := openCopy(t)
			content := text(9<<20 + 5)
			video := from.AddFileIn(trip, "video.mp4", []byte(content))
			fault(from, to, video)
			b.keepCopy(trip)
			b.wantCopied(1, 0)
			b.wantTree("account-2", map[string]string{"Copies from a@example.com/Trip/video.mp4": content})
		})
	}
}

func TestDamagedSecondCopyIsMadeAgain(t *testing.T) {
	b, from, to, trip, _ := openCopy(t)
	from.AddFileIn(trip, "a.txt", []byte("text"))
	to.CorruptNext()
	b.keepCopy(trip)
	if got := b.copies(); got[0].Problem == "" || got[0].Left != 1 || got[0].CompleteAt != nil {
		t.Fatalf("a damaged copy looks fine: %+v", got)
	}
	b.copyNow()
	b.wantCopied(1, 0)
	b.wantTree("account-2", map[string]string{"Copies from a@example.com/Trip/a.txt": "text"})
}

func TestCopyThatCannotWork(t *testing.T) {
	b, from, to, trip, _ := openCopy(t)
	from.AddFileIn(trip, "a.txt", []byte("text"))
	file := from.AddFile("b.txt", nil)
	wantSync(t, b.handler, b.cookie, "")
	for path, account := range map[string]string{trip: "account-1", file: "account-2", "unknown": "account-2"} {
		resp := send(b.handler, "PUT", "/api/accounts/account-1/files/"+path+"/copy", fmt.Sprintf(`{"toAccountId":%q}`, account), b.cookie)
		if resp.StatusCode < 400 {
			t.Errorf("copy of %s to %s: %d", path, account, resp.StatusCode)
		}
	}
	to.Limit = 1
	b.keepCopy(trip)
	if got := b.copies(); !strings.Contains(got[0].Problem, "full") || got[0].CompleteAt != nil {
		t.Errorf("full account: %+v", got)
	}
}

func TestCopiesAreNotCopiedBack(t *testing.T) {
	b, from, to, trip, _ := openCopy(t)
	from.AddFileIn(trip, "a.txt", []byte("text"))
	b.keepCopy(trip)
	b.wantCopied(1, 0)
	for _, id := range to.IDs() {
		resp := send(b.handler, "PUT", "/api/accounts/account-2/files/"+id+"/copy", `{"toAccountId":"account-1"}`, b.cookie)
		if resp.StatusCode < 400 {
			t.Errorf("%s was copied back", id)
		}
	}
}

func TestTrashedCopyIsMadeAgain(t *testing.T) {
	b, from, to, trip, _ := openCopy(t)
	from.AddFileIn(trip, "a.txt", []byte("text"))
	b.keepCopy(trip)
	b.wantCopied(1, 0)
	for _, id := range to.IDs() {
		to.Trash(id, true)
	}
	b.copyNow()
	b.wantCopied(1, 0)
	b.wantTree("account-2", map[string]string{"Copies from a@example.com/Trip/a.txt": "text"})
}

func TestSameTimeButOtherContentIsNotCalledCopied(t *testing.T) {
	b, from, _, trip, _ := openCopy(t)
	from.AddFileIn(trip, "a.txt", []byte("one"))
	b.keepCopy(trip)
	b.wantCopied(1, 0)
	before := b.copies()[0].CompleteAt
	for _, id := range from.IDs() {
		from.Trash(id, id != trip)
	}
	from.AddFileIn(trip, "a.txt", []byte("two")) // the fake gives both the same time
	b.copyNow()
	if got := b.copies()[0]; got.Problem == "" || got.Left != 1 || !got.CompleteAt.Equal(*before) {
		t.Errorf("copies = %+v", got)
	}
}

func TestStoppingOrMovingACopyDuringARun(t *testing.T) {
	for name, change := range map[string]struct{ method, body, now string }{
		"stop":    {"DELETE", "", ""},
		"account": {"PUT", `{"toAccountId":"account-3"}`, "account-3"},
	} {
		t.Run(name, func(t *testing.T) {
			b, from, to, trip, _ := openCopy(t)
			from.AddFileIn(trip, "a.txt", []byte("text"))
			b.keepCopy(trip)
			b.wantCopied(1, 0)
			for _, id := range to.IDs() {
				if to.Name(id) == "Trip" {
					to.Trash(id, true)
				}
			}
			to.OnFolder(func() { b.do(change.method, trip+"/copy", change.body, http.StatusNoContent) })
			b.copyNow()
			now := ""
			for _, c := range b.copies() {
				now += c.ToAccountID + c.Problem
			}
			if now != change.now {
				t.Errorf("copies = %q, want %q", now, change.now)
			}
			b.wantTree("account-2", nil)
			if change.now != "" {
				b.wantTree(change.now, map[string]string{"Copies from a@example.com/Trip/a.txt": "text"})
			}
		})
	}
}

func TestCompleteMeansWhenTheFilesWereListed(t *testing.T) {
	google, all := fakegoogle.NewTogether("a@example.com", "b@example.com")
	handler, clock := startAt(t, filepath.Join(t.TempDir(), "trove.db"), google)
	b := browser{t, handler, login(t, handler)}
	for range all {
		finish(t, handler, signIn(t, handler, b.cookie), b.cookie, "connected")
	}
	trip := all[0].AddFolder("Trip", "")
	b.keepCopy(trip)
	b.wantCopied(0, 0)
	all[0].AddFolder("Day 1", trip)
	started := clock.now
	all[1].OnFolder(func() { clock.later.Store(int64(time.Hour)) })
	b.copyNow()
	b.wantCopied(0, 0)
	if at := b.copies()[0].CompleteAt; at.After(started) {
		t.Errorf("complete at %v, but the files were listed at %v", at, started)
	}
}

func TestChangedUploadsAreCopied(t *testing.T) {
	b, _, _, trip, _ := openCopy(t)
	wantSync(t, b.handler, b.cookie, "")
	b.upload(trip, "Budget.txt", "one", 60_000)
	b.keepCopy(trip)
	b.wantCopied(1, 0)
	b.upload(trip, "Budget.txt", "two", 120_000)
	b.copyNow()
	if got := b.copies()[0]; got.Problem != "" || got.Left != 0 {
		t.Errorf("copies = %+v", got)
	}
	const in = "Copies from a@example.com/Trip/"
	b.wantTree("account-2", map[string]string{in + "Budget.txt": "two", in + "Older versions/Budget (1970-01-01 00.01).txt": "one"})
}

func TestContentOfAnEarlierUploadIsNotCalledCopied(t *testing.T) {
	b, from, to, trip, _ := openCopy(t)
	b.keepCopy(trip)
	b.wantCopied(0, 0)
	folder := ""
	for _, id := range to.IDs() {
		if to.Name(id) == "Trip" {
			folder = id
		}
	}
	from.AddFileIn(trip, "a.txt", []byte("two"))
	id := b.call("POST", "/api/uploads", fmt.Sprintf(`{"accountId":"account-2","folderId":%q,"name":"a.txt","size":3,"modified":1577836800000}`, folder)).ID
	to.DropAfter(3)
	b.piece(id, 0, "one") // arrived, but nobody knows yet
	b.copyNow()
	if got := b.copies()[0]; got.Problem == "" || got.Copied != 0 {
		t.Errorf("copies = %+v", got)
	}
}

func TestSameCopyTwice(t *testing.T) {
	b, from, _, trip, _ := openCopy(t)
	from.AddFileIn(trip, "a.txt", []byte("text"))
	b.keepCopy(trip)
	b.keepCopy(trip)
	b.copies()
	b.wantTree("account-2", map[string]string{"Copies from a@example.com/Trip/a.txt": "text"})
}
