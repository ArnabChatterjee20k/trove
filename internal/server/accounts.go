package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

const signInTime = 15 * time.Minute

// signIns remembers Google sign-ins that were started here, so nobody can slip
// their own account in with a forged link.
type signIns struct {
	mu      sync.Mutex
	waiting map[string]signIn
}

type signIn struct {
	verifier string
	session  []byte
	expires  time.Time
}

func (s *signIns) add(state string, in signIn, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting == nil {
		s.waiting = map[string]signIn{}
	}
	for old, w := range s.waiting {
		if !now.Before(w.expires) {
			delete(s.waiting, old)
		}
	}
	s.waiting[state] = in
}

// take returns the verifier once, and only to the login that started the sign-in.
func (s *signIns) take(state string, session []byte, now time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, ok := s.waiting[state]
	if !ok || !bytes.Equal(in.session, session) {
		return "", false
	}
	delete(s.waiting, state)
	return in.verifier, now.Before(in.expires)
}

// adapters keeps one adapter per account, so access tokens are reused.
type adapters struct {
	mu   sync.Mutex
	open map[string]openAdapter
}

type openAdapter struct {
	secret  string
	adapter storage.Adapter
}

// adapter opens a connected account.
func (s *server) adapter(a store.ConnectedAccount) (storage.Adapter, error) {
	if s.Google == nil || a.Secret == "" {
		return nil, storage.ErrUnauthorized
	}
	s.adapters.mu.Lock()
	defer s.adapters.mu.Unlock()
	if o := s.adapters.open[a.ID]; o.adapter != nil && o.secret == a.Secret {
		return o.adapter, nil
	}
	if s.adapters.open == nil {
		s.adapters.open = map[string]openAdapter{}
	}
	o := openAdapter{a.Secret, s.Google.Open(a.Secret)}
	s.adapters.open[a.ID] = o
	return o.adapter, nil
}

type accountJSON struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Used  int64  `json:"used"`
	Limit int64  `json:"limit"` // 0 means no limit
	// Problem is "reconnect" or "unavailable" when the account can't be read.
	Problem string `json:"problem,omitempty"`
}

func (s *server) listAccounts(w http.ResponseWriter, r *http.Request) {
	connected, err := s.Store.Accounts(r.Context())
	if err != nil {
		internalError(w, "read accounts", err)
		return
	}
	accounts := make([]accountJSON, len(connected))
	var wait sync.WaitGroup
	for i, a := range connected {
		wait.Go(func() {
			accounts[i] = accountJSON{ID: a.ID, Email: a.Email}
			space, err := s.space(r.Context(), a)
			switch {
			case errors.Is(err, storage.ErrUnauthorized):
				accounts[i].Problem = "reconnect"
			case err != nil:
				log.Printf("read space of account %s: %v", a.ID, err)
				accounts[i].Problem = "unavailable"
			default:
				accounts[i].Used, accounts[i].Limit = space.Used, space.Limit
			}
		})
	}
	wait.Wait()
	writeJSON(w, map[string]any{"accounts": accounts, "canConnect": s.Google != nil})
}

func (s *server) space(ctx context.Context, a store.ConnectedAccount) (storage.Space, error) {
	adapter, err := s.adapter(a)
	if err != nil {
		return storage.Space{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return adapter.Space(ctx)
}

func (s *server) disconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.RemoveAccount(r.Context(), r.PathValue("id")); err != nil {
		internalError(w, "disconnect account", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) startSignIn(w http.ResponseWriter, r *http.Request) {
	if s.Google == nil {
		writeError(w, http.StatusConflict, "Set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET in .env first.")
		return
	}
	if r.Host != s.PublicURL.Host {
		writeError(w, http.StatusConflict,
			"Google only allows this on the computer Trove runs on. Open "+s.PublicURL.String()+" there.")
		return
	}
	state, verifier := rand.Text(), rand.Text()+rand.Text() // Google wants 43 characters or more
	s.signIns.add(state, signIn{verifier, s.sessionOf(r), s.Now().Add(signInTime)}, s.Now())
	writeJSON(w, map[string]string{"url": s.Google.SignInURL(state, verifier)})
}

// finishSignIn is where Google sends the browser back to.
func (s *server) finishSignIn(w http.ResponseWriter, r *http.Request) {
	result := func(name string) {
		http.Redirect(w, r, "/accounts?"+url.Values{"google": {name}}.Encode(), http.StatusSeeOther)
	}
	q := r.URL.Query()
	verifier, ok := s.signIns.take(q.Get("state"), s.sessionOf(r), s.Now())
	switch {
	case !ok || s.Google == nil:
		result("expired")
		return
	case q.Get("code") == "":
		result("cancelled")
		return
	}
	account, secret, err := s.Google.Connect(r.Context(), q.Get("code"), verifier)
	if err != nil {
		log.Printf("connect Google account: %v", err)
		result("failed")
		return
	}
	if err := s.Store.SaveAccount(r.Context(), account, secret); err != nil {
		internalError(w, "save account", err)
		return
	}
	result("connected")
}

// sessionOf identifies the login of a request that passed loggedIn.
func (s *server) sessionOf(r *http.Request) []byte {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	return s.hash(cookie.Value)
}
