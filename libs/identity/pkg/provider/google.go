package provider

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Google mirrors ntx-apps/libs/identity/src/api/provider/providers/google.service.ts.
type Google struct {
	clientID     string
	clientSecret string
	// authority replaces Google's three hosts (sign-in, token, profile); tests point it at a
	// local server. Empty means Google's own.
	authority string
}

// ErrGoogleUnverifiedEmail: Google said the account's address is not verified.
var ErrGoogleUnverifiedEmail = errors.New("google: the account's email address is not verified by Google")

// GoogleAuthority is GOOGLE_AUTHORITY: one base URL standing in for Google's sign-in, token and
// profile hosts (<base>/o/oauth2/v2/auth, <base>/token, <base>/v1/userinfo). In production
// (NODE_ENV or APP_ENV) only an https one is taken: a plain-http one is a test stand-in.
func GoogleAuthority() string {
	a := strings.TrimRight(strings.TrimSpace(os.Getenv("GOOGLE_AUTHORITY")), "/")
	if a != "" && (strings.HasPrefix(a, "https://") || !production()) {
		return a
	}
	if a != "" {
		slog.Warn("identity: GOOGLE_AUTHORITY is not https and is ignored in production", "authority", a)
	}
	return ""
}

// GoogleAuthorizeURL is the sign-in page: at GoogleAuthority when one is set, else Google's.
func GoogleAuthorizeURL() string {
	return (&Google{authority: GoogleAuthority()}).endpoint("https://accounts.google.com/o/oauth2/v2/auth", "/o/oauth2/v2/auth")
}

func (p *Google) endpoint(google, path string) string {
	if p.authority != "" {
		return p.authority + path
	}
	return google
}

// NewGoogle reads GOOGLE_CLIENT_ID / GOOGLE_CLIENT_SECRET from env. Missing
// credentials are tolerated — the returned provider's Authorize will produce
// a malformed URL but Exchange/Profile will fail predictably.
func NewGoogle() *Google {
	return &Google{
		clientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		clientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		authority:    GoogleAuthority(),
	}
}

func (p *Google) Name() string { return "google" }

func (p *Google) Authorize(state, redirectURI string) string {
	return buildAuthorizeURL(
		p.endpoint("https://accounts.google.com/o/oauth2/v2/auth", "/o/oauth2/v2/auth"),
		p.clientID, redirectURI,
		"openid email profile", state, nil,
	)
}

func (p *Google) Exchange(code, redirectURI string) (*Token, error) {
	body := url.Values{}
	body.Set("code", code)
	body.Set("client_id", p.clientID)
	body.Set("client_secret", p.clientSecret)
	body.Set("redirect_uri", redirectURI)
	body.Set("grant_type", "authorization_code")
	resp, err := http.Post(p.endpoint("https://oauth2.googleapis.com/token", "/token"),
		"application/x-www-form-urlencoded", strings.NewReader(body.Encode()))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, errors.New("google: token exchange failed")
	}
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &Token{
		AccessToken: out.AccessToken, RefreshToken: out.RefreshToken,
		ExpiresIn: out.ExpiresIn, Scope: out.Scope, TokenType: out.TokenType,
	}, nil
}

func (p *Google) Profile(token string) (*Profile, error) {
	req, err := http.NewRequest("GET", p.endpoint("https://openidconnect.googleapis.com/v1/userinfo", "/v1/userinfo"), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, errors.New("google: profile fetch failed")
	}
	raw, _ := io.ReadAll(resp.Body)
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	id, _ := data["sub"].(string)
	email, _ := data["email"].(string)
	name, _ := data["name"].(string)
	picture, _ := data["picture"].(string)
	// An address Google has not verified is not proof the person owns it: signing in with it
	// could reach someone else's account here.
	if v, ok := data["email_verified"]; ok && !truthy(v) {
		return nil, ErrGoogleUnverifiedEmail
	}
	return &Profile{
		ID: id, Email: email, Name: name, AvatarURL: picture,
		Provider: p.Name(), RawPayload: data,
	}, nil
}
