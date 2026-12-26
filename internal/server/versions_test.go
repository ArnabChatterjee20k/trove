package server_test

import (
	"encoding/json"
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
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil || len(answer.Versions) != 3 {
		t.Fatalf("%+v, %v", answer, err)
	}
	for i, want := range []struct{ content, name string }{
		{"the third", "notes (2020-01-01 02.00).txt"},
		{"second", "notes (2020-01-01 01.00).txt"},
		{"one", "notes (2020-01-01 00.00).txt"},
	} {
		v := answer.Versions[i]
		resp := send(handler, "GET", path+"/"+v.ID, "", cookie)
		body, err := io.ReadAll(resp.Body)
		if err != nil || string(body) != want.content || v.Size != len(want.content) || v.Kept != (i == 0) ||
			resp.Header.Get("Content-Disposition") != `attachment; filename="`+want.name+`"` {
			t.Errorf("version %d: %+v %q %v, %v", i, v, body, resp.Header, err)
		}
	}
	wantStatus(t, send(handler, "GET", path+"/unknown", "", cookie), http.StatusNotFound)
	wantStatus(t, send(handler, "GET", "/api/accounts/account-1/files/unknown/versions", "", cookie), http.StatusNotFound)
}
