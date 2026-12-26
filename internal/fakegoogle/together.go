package fakegoogle

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
)

// Together puts several accounts behind one address, like the real Google.
// Their files have the same IDs, to catch mix-ups.
type Together struct {
	mu       sync.Mutex
	accounts []*Google
	signIns  int
}

// NewTogether returns one empty account for each address.
func NewTogether(emails ...string) (*Together, []*Google) {
	t := &Together{accounts: make([]*Google, len(emails))}
	for i, email := range emails {
		g := New()
		g.Email = email
		g.id = fmt.Sprintf("account-%d", i+1)
		g.accessToken, g.refreshToken = g.id+"-access", g.id+"-refresh"
		t.accounts[i] = g
	}
	return t, t.accounts
}

// ServeHTTP implements http.Handler. Each sign-in is by the next account.
func (t *Together) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/o/oauth2/v2/auth" {
		t.mu.Lock()
		g := t.accounts[t.signIns%len(t.accounts)]
		t.signIns++
		t.mu.Unlock()
		g.ServeHTTP(w, r)
		return
	}
	secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if r.URL.Path == "/token" {
		secret = r.PostFormValue("refresh_token") + r.PostFormValue("code")
	}
	for _, g := range t.accounts {
		if strings.HasPrefix(secret, g.id+"-") {
			g.ServeHTTP(w, r)
			return
		}
	}
	writeError(w, http.StatusUnauthorized, "authError")
}
