package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

type folder struct{ AccountID, ID string }

func (b browser) folder(account, parent, name string, size, want int) folder {
	b.t.Helper()
	resp := send(b.handler, "POST", "/api/folders",
		fmt.Sprintf(`{"accountId":%q,"parentId":%q,"name":%q,"size":%d}`, account, parent, name, size), b.cookie)
	var f folder
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil || resp.StatusCode != want {
		b.t.Errorf("%q: status %d, %v, want %d", name, resp.StatusCode, err, want)
	}
	return f
}

func TestMakeFolders(t *testing.T) {
	b, google := openBrowser(t)
	google.DropCreate()
	trip := b.folder("", "", "Trip", 0, http.StatusOK)
	day := b.folder(trip.AccountID, trip.ID, "Day 1", 0, http.StatusOK)
	wantFolder(t, b.handler, b.cookie, "?account="+day.AccountID+"&folder="+day.ID, "Trip/ Day 1/")
	if again := b.folder("", "", "Trip", 0, http.StatusOK); again != trip {
		t.Fatalf("second time = %v, want %v", again, trip)
	}
	wantSync(t, b.handler, b.cookie, "")
	if n := len(google.IDs()); n != 2 {
		t.Fatalf("%d folders, want 2", n)
	}

	google.Trash(trip.ID, true) // Trove doesn't know yet
	b.folder(trip.AccountID, trip.ID, "Day 2", 0, http.StatusNotFound)
	if fresh := b.folder("", "", "Trip", 0, http.StatusOK); fresh == trip {
		t.Fatal("got the folder in the trash")
	}
	b.folder("", "", "", 0, http.StatusBadRequest)
	b.folder("", trip.ID, "x", 0, http.StatusBadRequest)
	b.folder("account-9", "", "x", 0, http.StatusNotFound)
}

func TestTwoTabsMakeOneFolder(t *testing.T) {
	b, _ := openBrowser(t)
	made := make(chan folder, 2)
	for range 2 {
		go func() { made <- b.folder("", "", "Trip", 0, http.StatusOK) }()
	}
	if first, second := <-made, <-made; first != second {
		t.Fatalf("got two folders: %v and %v", first, second)
	}
}

func TestFolderGoesWhereItIsAlready(t *testing.T) {
	b, all := openThree(t)
	all[0].Limit, all[1].Limit, all[2].Limit = 100, 300, 200
	trip := b.folder("", "", "Trip", 250, http.StatusOK)
	if trip.AccountID != "account-2" {
		t.Fatalf("made in %s, want the roomiest", trip.AccountID)
	}
	all[1].Limit = 1 // full now, but the files may be there already
	if again := b.folder("", "", "Trip", 250, http.StatusOK); again != trip {
		t.Fatalf("again = %v, want %v", again, trip)
	}
	if other := b.folder("account-1", "", "Trip", 0, http.StatusOK); other.AccountID != "account-1" {
		t.Fatalf("made in %s, want the chosen account", other.AccountID)
	}
	b.folder("", "", "Big", 250, http.StatusInsufficientStorage)
}

func TestFolderAfterALongOutage(t *testing.T) {
	b, google := openBrowser(t)
	trip := b.folder("", "", "Trip", 0, http.StatusOK)
	google.DropCreate()
	google.FailAfterDrop(1000)
	b.folder(trip.AccountID, trip.ID, "Day 1", 0, http.StatusServiceUnavailable)
	b.folder(trip.AccountID, trip.ID, "Day 1", 0, http.StatusServiceUnavailable) // still down
	google.FailNext(0, 0, "")
	day := b.folder(trip.AccountID, trip.ID, "Day 1", 0, http.StatusOK)
	if ids := google.IDs(); len(ids) != 2 || day.ID != ids[1] {
		t.Fatalf("folders = %v, got %v, want the one from the first try", ids, day)
	}
}
