package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"trove/internal/fakegoogle"
)

const step = 256 << 10

type progress struct {
	ID              string
	Received        int64
	Done, Unchanged bool
	Status          int
}

type browser struct {
	t       *testing.T
	handler http.Handler
	cookie  *http.Cookie
}

func (b browser) call(method, path, body string) progress {
	b.t.Helper()
	resp := send(b.handler, method, path, body, b.cookie)
	p := progress{}
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		b.t.Fatal(err)
	}
	p.Status = resp.StatusCode
	return p
}

func (b browser) start(name string, size int) progress {
	b.t.Helper()
	return b.call("POST", "/api/uploads", fmt.Sprintf(`{"name":%q,"size":%d,"modified":1600000000123}`, name, size))
}

func (b browser) piece(id string, offset int64, content string) progress {
	b.t.Helper()
	return b.call("PUT", fmt.Sprintf("/api/uploads/%s?offset=%d", id, offset), content)
}

func (b browser) want(got, want progress) {
	b.t.Helper()
	want.ID = got.ID
	if want.Status == 0 {
		want.Status = http.StatusOK
	}
	if got != want {
		b.t.Fatalf("got %+v, want %+v", got, want)
	}
}

// wantStored checks the only file in the account and that Trove lists it.
func (b browser) wantStored(content string) {
	b.t.Helper()
	var body struct{ Files []struct{ ID string } }
	if err := json.NewDecoder(send(b.handler, "GET", "/api/files", "", b.cookie).Body).Decode(&body); err != nil {
		b.t.Fatal(err)
	}
	if len(body.Files) != 1 {
		b.t.Fatalf("%d files, want 1", len(body.Files))
	}
	resp := send(b.handler, "GET", "/api/accounts/account-1/files/"+body.Files[0].ID+"/content", "", b.cookie)
	if got, err := io.ReadAll(resp.Body); err != nil || string(got) != content {
		b.t.Fatalf("stored %d different bytes, %v", len(got), err)
	}
}

func text(n int) string { return strings.Repeat("0123456789abcdef!", n/17+1)[:n] }

func openBrowser(t *testing.T) (browser, *fakegoogle.Google) {
	google := fakegoogle.New()
	handler, cookie := connected(t, google)
	return browser{t, handler, cookie}, google
}

func TestUpload(t *testing.T) {
	b, _ := openBrowser(t)
	content := text(3*step + 5)
	id := b.start("a.bin", len(content)).ID
	b.want(b.piece(id, 0, content[:2*step]), progress{Received: 2 * step})
	b.want(b.piece(id, 0, content[:2*step]), progress{Received: 2 * step}) // sent twice
	b.want(b.piece(id, 2*step, content[2*step:2*step+9]), progress{Status: http.StatusBadRequest})
	b.want(b.piece(id, 2*step, content[2*step:]), progress{Received: int64(len(content)), Done: true})
	b.wantStored(content)
	b.want(b.start("a.bin", len(content)), progress{Received: int64(len(content)), Done: true, Unchanged: true})
}

func TestUploadEmptyFile(t *testing.T) {
	b, _ := openBrowser(t)
	b.want(b.piece(b.start("empty", 0).ID, 0, ""), progress{Done: true})
	b.wantStored("")
}

func TestUploadContinuesAfterADroppedConnection(t *testing.T) {
	content := text(4*step + 5)
	for _, arrived := range []int{0, step, 3 * step, len(content)} {
		t.Run(fmt.Sprint(arrived), func(t *testing.T) {
			b, google := openBrowser(t)
			id := b.start("a.bin", len(content)).ID
			google.DropAfter(arrived)
			b.want(b.piece(id, 0, content), progress{Status: http.StatusServiceUnavailable})

			p := b.call("GET", "/api/uploads/"+id, "")
			b.want(p, progress{Received: int64(arrived), Done: arrived == len(content)})
			if !p.Done {
				b.want(b.piece(id, p.Received, content[p.Received:]), progress{Received: int64(len(content)), Done: true})
			}
			b.wantStored(content)
		})
	}
}

func TestUploadContinuesAfterARestart(t *testing.T) {
	path, google := filepath.Join(t.TempDir(), "trove.db"), fakegoogle.New()
	handler, _ := startAt(t, path, google)
	cookie := login(t, handler)
	finish(t, handler, signIn(t, handler, cookie), cookie, "connected")
	content := text(2 * step)
	first := browser{t, handler, cookie}
	id := first.start("a.bin", len(content)).ID
	first.piece(id, 0, content[:step])

	handler, _ = startAt(t, path, google)
	b := browser{t, handler, cookie}
	again := b.start("a.bin", len(content)) // the same file is chosen again
	if again.ID != id || again.Received != step {
		t.Fatalf("got %+v, want to continue %s at %d", again, id, step)
	}
	b.piece(id, step, content[step:])
	b.wantStored(content)
}

func TestDamagedUploadIsNotKept(t *testing.T) {
	b, google := openBrowser(t)
	google.CorruptNext()
	b.want(b.piece(b.start("a.txt", 5).ID, 0, "hello"), progress{Status: http.StatusBadGateway})
	wantSync(t, b.handler, b.cookie, "")
	wantFolder(t, b.handler, b.cookie, "", "")
	b.want(b.piece(b.start("a.txt", 5).ID, 0, "hello"), progress{Received: 5, Done: true})
	b.wantStored("hello")
}

func TestUploadStartsAgain(t *testing.T) {
	b, google := openBrowser(t)
	id := b.start("a.txt", 5).ID
	google.ExpireUploads()
	b.want(b.piece(id, 0, "hello"), progress{Status: http.StatusGone})
	again := b.start("a.txt", 5)
	if again.ID == id {
		t.Fatal("continued an expired upload")
	}
	wantStatus(t, send(b.handler, "DELETE", "/api/uploads/"+again.ID, "", b.cookie), http.StatusNoContent)
	b.want(b.piece(again.ID, 0, "hello"), progress{Status: http.StatusGone})
}

func TestUploadIsRefused(t *testing.T) {
	b, _ := openBrowser(t)
	b.want(b.start("huge", 16<<30), progress{Status: http.StatusInsufficientStorage})
	b.want(b.call("POST", "/api/uploads", `{"name":"a","accountId":"account-1","folderId":"gone"}`), progress{Status: http.StatusNotFound})
	b.want(b.call("POST", "/api/uploads", `{"name":""}`), progress{Status: http.StatusBadRequest})
}

func (b browser) trashAll(google *fakegoogle.Google) {
	b.t.Helper()
	var body struct{ Files []struct{ ID string } }
	if err := json.NewDecoder(send(b.handler, "GET", "/api/files", "", b.cookie).Body).Decode(&body); err != nil {
		b.t.Fatal(err)
	}
	for _, f := range body.Files {
		google.Trash(f.ID, true)
	}
}

func TestDamagedCopyIsNotUnchanged(t *testing.T) {
	b, google := openBrowser(t)
	google.CorruptNext()
	google.DropAfter(5)
	b.want(b.piece(b.start("a.txt", 5).ID, 0, "hello"), progress{Status: http.StatusServiceUnavailable})
	wantSync(t, b.handler, b.cookie, "") // now the damaged copy is in the list
	again := b.start("a.txt", 5)
	b.want(again, progress{})
	b.want(b.piece(again.ID, 0, "hello"), progress{Received: 5, Done: true})
	b.wantStored("hello")
	wantSync(t, b.handler, b.cookie, "")
	b.wantStored("hello")
}

func TestTrashedFileIsNotUnchanged(t *testing.T) {
	for _, lostAnswer := range []bool{false, true} {
		for _, sync := range []bool{false, true} {
			t.Run(fmt.Sprintf("lost answer %v, sync %v", lostAnswer, sync), func(t *testing.T) {
				b, google := openBrowser(t)
				id := b.start("a.txt", 5).ID
				if lostAnswer {
					google.DropAfter(5)
				}
				b.piece(id, 0, "hello")
				wantSync(t, b.handler, b.cookie, "")
				b.trashAll(google)
				if sync {
					wantSync(t, b.handler, b.cookie, "")
				}
				again := b.start("a.txt", 5)
				b.want(again, progress{})
				b.want(b.piece(again.ID, 0, "hello"), progress{Received: 5, Done: true})
				b.wantStored("hello")
			})
		}
	}
}

func TestSamePieceAgainAfterADroppedConnection(t *testing.T) {
	b, google := openBrowser(t)
	content := text(3 * step)
	id := b.start("a.bin", len(content)).ID
	google.DropAfter(step)
	b.want(b.piece(id, 0, content), progress{Status: http.StatusServiceUnavailable})
	b.want(b.piece(id, 0, content), progress{Received: step}) // without asking for progress first
	b.want(b.piece(id, step, content[step:]), progress{Received: 3 * step, Done: true})
	b.wantStored(content)
}

func TestShorterPieceAfterALostAnswer(t *testing.T) {
	b, google := openBrowser(t)
	content := text(2 * step)
	id := b.start("a.bin", len(content)).ID
	google.DropAfter(2 * step)
	b.piece(id, 0, content)
	b.want(b.piece(id, 0, content[:step]), progress{Received: 2 * step, Done: true})
	b.wantStored(content)
}

func TestUploadIntoATrashedFolder(t *testing.T) {
	google := fakegoogle.New()
	trip := google.AddFolder("Trip", "")
	handler, cookie := connected(t, google)
	b := browser{t, handler, cookie}
	google.Trash(trip, true)
	b.want(b.call("POST", "/api/uploads", `{"name":"a","accountId":"account-1","folderId":"`+trip+`"}`), progress{Status: http.StatusNotFound})
}

func TestBrokenSessionStartsAgain(t *testing.T) {
	b, google := openBrowser(t)
	id := b.start("a.txt", 5).ID
	google.FailNext(1, http.StatusForbidden, "forbidden")
	b.want(b.piece(id, 0, "hello"), progress{Status: http.StatusGone})
}

func TestTwoTabsShareOneUpload(t *testing.T) {
	b, _ := openBrowser(t)
	ids := make(chan string, 2)
	for range 2 {
		go func() { ids <- b.start("a.txt", 5).ID }()
	}
	if first, second := <-ids, <-ids; first != second {
		t.Fatal("the same file is being uploaded twice")
	}
}

// wantRetried uploads a.txt again and checks that a good copy is there, next to
// nothing else that has its name.
func (b browser) wantRetried() {
	b.t.Helper()
	wantSync(b.t, b.handler, b.cookie, "")
	again := b.start("a.txt", 5)
	if again.Done {
		b.t.Fatal("a damaged copy counts as uploaded")
	}
	b.want(b.piece(again.ID, again.Received, "hello"[again.Received:]), progress{Received: 5, Done: true})
	b.wantStored("hello")
}

func TestDamagedCopyThatArrivesLate(t *testing.T) {
	b, google := openBrowser(t)
	google.CorruptNext()
	google.DelayNext()
	id := b.start("a.txt", 5).ID
	b.want(b.piece(id, 0, "hello"), progress{Status: http.StatusServiceUnavailable})
	b.want(b.call("GET", "/api/uploads/"+id, ""), progress{})
	b.want(b.call("GET", "/api/uploads/"+id, ""), progress{Status: http.StatusBadGateway})
	b.wantRetried()
}

func TestGoodCopyThatArrivesLate(t *testing.T) {
	b, google := openBrowser(t)
	google.DelayNext()
	id := b.start("a.txt", 5).ID
	b.piece(id, 0, "hello")
	b.want(b.call("GET", "/api/uploads/"+id, ""), progress{})
	b.want(b.call("GET", "/api/uploads/"+id, ""), progress{Received: 5, Done: true})
	b.wantStored("hello")
}

func TestCancelAfterALostAnswer(t *testing.T) {
	b, google := openBrowser(t)
	google.CorruptNext()
	google.DropAfter(5)
	id := b.start("a.txt", 5).ID
	b.piece(id, 0, "hello")
	wantStatus(t, send(b.handler, "DELETE", "/api/uploads/"+id, "", b.cookie), http.StatusNoContent)
	b.wantRetried()
}

func TestForgottenUploadIsNotTrusted(t *testing.T) {
	path, google := filepath.Join(t.TempDir(), "trove.db"), fakegoogle.New()
	handler, _ := startAt(t, path, google)
	cookie := login(t, handler)
	finish(t, handler, signIn(t, handler, cookie), cookie, "connected")
	google.CorruptNext()
	google.DropAfter(5)
	first := browser{t, handler, cookie}
	first.piece(first.start("a.txt", 5).ID, 0, "hello")

	// A new database, as if the data volume was lost.
	handler, cookie = connected(t, google)
	wantFolder(t, handler, cookie, "", "a.txt.trove-partial")
	b := browser{t, handler, cookie}
	if b.start("a.txt", 5).Done {
		t.Fatal("a damaged copy counts as uploaded")
	}
}

func TestEditedFileIsNeverTrashed(t *testing.T) {
	b, google := openBrowser(t)
	id := b.start("a.txt", 5).ID
	b.piece(id, 0, "hello")
	var body struct{ Files []struct{ ID string } }
	if err := json.NewDecoder(send(b.handler, "GET", "/api/files", "", b.cookie).Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	google.Replace(body.Files[0].ID, []byte("HELLO"))
	b.call("GET", "/api/uploads/"+id, "")
	b.start("a.txt", 5)
	wantSync(t, b.handler, b.cookie, "")
	b.wantStored("HELLO")
}

func TestLostAnswerToTheRename(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run(fmt.Sprintf("edited %v", edited), func(t *testing.T) {
			b, google := openBrowser(t)
			google.DropRename()
			b.want(b.piece(b.start("a.txt", 5).ID, 0, "hello"), progress{Status: http.StatusServiceUnavailable})
			wantSync(t, b.handler, b.cookie, "")
			if !edited {
				b.want(b.start("a.txt", 5), progress{Received: 5, Done: true})
				b.wantStored("hello")
				return
			}
			google.Replace(google.IDs()[0], []byte("HELLO"))
			b.want(b.start("a.txt", 5), progress{}) // what was sent is no longer there
			b.wantStored("HELLO")
			wantSync(t, b.handler, b.cookie, "")
			b.wantStored("HELLO")
		})
	}
}

func TestOwnerTouchedAnUncheckedCopy(t *testing.T) {
	for name, touch := range map[string]func(g *fakegoogle.Google, id string){
		"same name":  func(g *fakegoogle.Google, id string) { g.Rename(id, "a.txt") },
		"other name": func(g *fakegoogle.Google, id string) { g.Rename(id, "b.txt") },
		"edited":     func(g *fakegoogle.Google, id string) { g.Replace(id, []byte("mine!")) },
	} {
		for _, ask := range []string{"GET", "POST"} {
			t.Run(name+" "+ask, func(t *testing.T) {
				b, google := openBrowser(t)
				google.CorruptNext()
				google.DropAfter(5)
				id := b.start("a.txt", 5).ID
				b.piece(id, 0, "hello")
				touch(google, google.IDs()[0])
				if ask == "GET" {
					b.want(b.call("GET", "/api/uploads/"+id, ""), progress{Status: http.StatusGone})
				} else {
					b.want(b.start("a.txt", 5), progress{})
				}
				if google.InTrash(google.IDs()[0]) {
					t.Fatal("the owner's file was moved to the trash")
				}
			})
		}
	}
}

func TestRenamedUncheckedCopyIsNotUnchangedAfterASync(t *testing.T) {
	for _, askFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("ask first %v", askFirst), func(t *testing.T) {
			b, google := openBrowser(t)
			google.CorruptNext()
			google.DropAfter(5)
			id := b.start("a.txt", 5).ID
			b.piece(id, 0, "hello")
			google.Rename(google.IDs()[0], "a.txt")
			wantSync(t, b.handler, b.cookie, "")
			if askFirst {
				b.want(b.call("GET", "/api/uploads/"+id, ""), progress{Status: http.StatusGone})
			}
			b.want(b.start("a.txt", 5), progress{})
			b.want(b.start("a.txt", 5), progress{})
			if google.InTrash(google.IDs()[0]) {
				t.Fatal("the owner's file was moved to the trash")
			}
		})
	}
}

func TestRenamedGoodCopyIsFinished(t *testing.T) {
	b, google := openBrowser(t)
	google.DropAfter(5)
	id := b.start("a.txt", 5).ID
	b.piece(id, 0, "hello")
	google.Rename(google.IDs()[0], "a.txt")
	b.want(b.call("GET", "/api/uploads/"+id, ""), progress{Received: 5, Done: true})
	wantSync(t, b.handler, b.cookie, "")
	again := b.start("a.txt", 5)
	if !again.Done {
		t.Fatal("a checked copy is uploaded again")
	}
	b.wantStored("hello")
}
