package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"
)

const (
	cookieName    = "trove_session"
	sessionLength = 30 * 24 * time.Hour

	// Limits guessing. Counted for everyone together, because behind Docker
	// every visitor can appear to have the same address.
	maxWrongPasswords = 10
	wrongPasswordTime = time.Minute
)

type guard struct {
	mu    sync.Mutex
	wrong []time.Time
}

// try checks a password unless there were too many wrong ones just now.
func (g *guard) try(now time.Time, check func() bool) (ok, limited bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for len(g.wrong) > 0 && now.Sub(g.wrong[0]) >= wrongPasswordTime {
		g.wrong = g.wrong[1:]
	}
	if len(g.wrong) >= maxWrongPasswords {
		return false, true
	}
	if !check() {
		g.wrong = append(g.wrong, now)
		return false, false
	}
	return true, false
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Send a password.")
		return
	}
	ok, limited := s.guard.try(s.Now(), func() bool {
		got, want := sha256.Sum256([]byte(body.Password)), sha256.Sum256([]byte(s.Password))
		return subtle.ConstantTimeCompare(got[:], want[:]) == 1
	})
	switch {
	case limited:
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "Too many wrong passwords. Try again in a minute.")
		return
	case !ok:
		writeError(w, http.StatusUnauthorized, "Wrong password.")
		return
	}
	token := rand.Text()
	if err := s.Store.AddSession(r.Context(), s.hash(token), s.Now(), s.Now().Add(sessionLength)); err != nil {
		internalError(w, "save login", err)
		return
	}
	setCookie(w, token, int(sessionLength.Seconds()))
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(cookieName); err == nil {
		if err := s.Store.RemoveSession(r.Context(), s.hash(cookie.Value)); err != nil {
			internalError(w, "end login", err)
			return
		}
	}
	setCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// loggedIn lets a request through only with a valid login.
func (s *server) loggedIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(cookieName)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "Log in first.")
			return
		}
		valid, err := s.Store.HasSession(r.Context(), s.hash(cookie.Value), s.Now())
		if err != nil {
			internalError(w, "check login", err)
			return
		}
		if !valid {
			writeError(w, http.StatusUnauthorized, "Log in first.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// setCookie leaves out Secure, because phones on the home network use plain
// HTTP. Lax, not Strict: the return from Google's sign-in needs the cookie.
func setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

// hash keeps usable logins out of the database. It includes the password, so
// a new password ends every login.
func (s *server) hash(token string) []byte {
	mac := hmac.New(sha256.New, []byte(s.Password))
	mac.Write([]byte(token))
	return mac.Sum(nil)
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func internalError(w http.ResponseWriter, action string, err error) {
	log.Printf("%s: %v", action, err)
	writeError(w, http.StatusInternalServerError, "Something went wrong. The server log has details.")
}
