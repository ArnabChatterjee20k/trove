package fakegoogle

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
)

const driveScope = "https://www.googleapis.com/auth/drive"

type signIn struct{ redirect, challenge string }

// SignOut makes Google forget the login, as if the owner removed Trove's access.
func (g *Google) SignOut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.signedOut = true
}

// ExpireAccess makes Google refuse the current access token until it is renewed.
func (g *Google) ExpireAccess() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.expired = true
}

// Refreshes counts how often an access token was renewed.
func (g *Google) Refreshes() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refreshes
}

// signIn agrees to everything at once instead of showing a page.
func (g *Google) signIn(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || q.Get("client_id") != ClientID || q.Get("scope") != driveScope ||
		q.Get("response_type") != "code" || q.Get("access_type") != "offline" || q.Get("code_challenge_method") != "S256" {
		http.Error(w, "invalid_request", http.StatusBadRequest)
		return
	}
	code := g.newID(g.id + "-code")
	g.codes[code] = signIn{q.Get("redirect_uri"), q.Get("code_challenge")}
	g.signedOut = false
	back.RawQuery = url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (g *Google) token(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, reason string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
	}
	if r.PostFormValue("client_id") != ClientID || r.PostFormValue("client_secret") != ClientSecret {
		fail(http.StatusUnauthorized, "invalid_client")
		return
	}
	answer := map[string]any{"access_token": g.accessToken, "expires_in": 3599, "scope": driveScope, "token_type": "Bearer"}
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		s, ok := g.codes[r.PostFormValue("code")]
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if !ok || s.redirect != r.PostFormValue("redirect_uri") || s.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			fail(http.StatusBadRequest, "invalid_grant")
			return
		}
		delete(g.codes, r.PostFormValue("code"))
		answer["refresh_token"] = g.refreshToken
	case "refresh_token":
		if g.signedOut || r.PostFormValue("refresh_token") != g.refreshToken {
			fail(http.StatusBadRequest, "invalid_grant")
			return
		}
		g.refreshes++
	default:
		fail(http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	g.expired = false
	writeJSON(w, answer)
}
