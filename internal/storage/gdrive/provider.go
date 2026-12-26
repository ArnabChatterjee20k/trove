package gdrive

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"trove/internal/storage"
)

// scope gives access to every file, so files made outside Trove show up too.
const scope = "https://www.googleapis.com/auth/drive"

// ProviderConfig is Trove's registration at Google.
type ProviderConfig struct {
	ClientID, ClientSecret string
	RedirectURL            string
	// FakeURL replaces every Google address in tests.
	FakeURL string
	Now     func() time.Time
	// Silence is how long an answer may stop arriving. 0 means a minute.
	Silence time.Duration
	// Wait replaces the pauses between attempts in tests.
	Wait func(ctx context.Context, d time.Duration) error
}

// Provider connects Google accounts.
type Provider struct {
	ProviderConfig
	client                    *http.Client
	apiURL, authURL, tokenURL string
}

var _ storage.Provider = (*Provider)(nil)

// NewProvider returns a provider for Trove's registration at Google.
func NewProvider(config ProviderConfig) *Provider {
	p := &Provider{
		ProviderConfig: config,
		client: &http.Client{Transport: patient{&http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: time.Minute, // no total limit: downloads can be long
			IdleConnTimeout:       90 * time.Second,
		}, cmp.Or(config.Silence, time.Minute)}},
		apiURL:   DefaultBaseURL,
		authURL:  "https://accounts.google.com/o/oauth2/v2/auth",
		tokenURL: "https://oauth2.googleapis.com/token",
	}
	if config.FakeURL != "" {
		p.apiURL = config.FakeURL
		p.authURL = config.FakeURL + "/o/oauth2/v2/auth"
		p.tokenURL = config.FakeURL + "/token"
	}
	return p
}

// SignInURL implements storage.Provider.
func (p *Provider) SignInURL(state, verifier string) string {
	challenge := sha256.Sum256([]byte(verifier))
	return p.authURL + "?" + url.Values{
		"client_id":             {p.ClientID},
		"redirect_uri":          {p.RedirectURL},
		"response_type":         {"code"},
		"scope":                 {scope},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"access_type":           {"offline"}, // asks for a login that lasts
		"prompt":                {"consent select_account"},
	}.Encode()
}

// Connect implements storage.Provider. The secret is Google's refresh token.
func (p *Provider) Connect(ctx context.Context, code, verifier string) (storage.Account, string, error) {
	t, err := p.requestToken(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {p.RedirectURL},
	})
	if err != nil {
		return storage.Account{}, "", err
	}
	if t.RefreshToken == "" || !slices.Contains(strings.Fields(t.Scope), scope) {
		return storage.Account{}, "", errors.New("gdrive: Google did not grant lasting access to Drive")
	}
	drive := New(p.apiURL, p.client, func(context.Context, string) (string, error) { return t.AccessToken, nil })
	var about struct {
		User struct {
			PermissionID string `json:"permissionId"`
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
	}
	err = drive.getJSON(ctx, "/drive/v3/about", url.Values{"fields": {"user(permissionId,emailAddress)"}}, &about)
	if err != nil {
		return storage.Account{}, "", err
	}
	if about.User.PermissionID == "" {
		return storage.Account{}, "", errors.New("gdrive: Google did not say which account this is")
	}
	return storage.Account{ID: about.User.PermissionID, Email: about.User.EmailAddress}, t.RefreshToken, nil
}

// Open implements storage.Provider.
func (p *Provider) Open(refreshToken string) storage.Adapter {
	d := New(p.apiURL, p.client, p.tokens(refreshToken))
	if p.Wait != nil {
		d.Wait = p.Wait
	}
	return d
}

// tokens returns access tokens, asking Google for a new one shortly before the
// last one expires.
func (p *Provider) tokens(refreshToken string) TokenSource {
	var mu sync.Mutex
	var current string
	var expires time.Time
	return func(ctx context.Context, refused string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if current != "" && current != refused && p.Now().Before(expires) {
			return current, nil
		}
		t, err := p.requestToken(ctx, url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {refreshToken},
		})
		if err != nil {
			return "", err
		}
		current = t.AccessToken
		expires = p.Now().Add(time.Duration(t.ExpiresIn)*time.Second - time.Minute)
		return current, nil
	}
}

type tokenJSON struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
}

func (p *Provider) requestToken(ctx context.Context, form url.Values) (tokenJSON, error) {
	form.Set("client_id", p.ClientID)
	form.Set("client_secret", p.ClientSecret)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenJSON{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client.Do(req)
	if err != nil {
		return tokenJSON{}, fmt.Errorf("gdrive: get token: %w", err)
	}
	defer closeBody(resp)
	var t tokenJSON
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&t)
	switch {
	case t.Error == "invalid_grant", // expired, revoked or used before
		t.Error == "unauthorized_client": // made for another client ID
		return tokenJSON{}, storage.ErrUnauthorized
	case resp.StatusCode != http.StatusOK:
		return tokenJSON{}, fmt.Errorf("gdrive: get token: status %d %s", resp.StatusCode, t.Error)
	case err != nil || t.AccessToken == "":
		return tokenJSON{}, errors.New("gdrive: get token: unreadable answer")
	}
	return t, nil
}
