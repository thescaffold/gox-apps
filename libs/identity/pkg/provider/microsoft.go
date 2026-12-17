package provider

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Microsoft signs people in with a Microsoft account, personal or work and school (Microsoft
// Entra ID), through the Microsoft identity platform (v2.0 endpoints).
//
// Env: MICROSOFT_CLIENT_ID, MICROSOFT_CLIENT_SECRET, MICROSOFT_TENANT ("common" by default: any
// work, school or personal account; "organizations", "consumers" or a tenant id narrow it), and
// MICROSOFT_AUTHORITY (https://login.microsoftonline.com by default; a national cloud's, such as
// https://login.microsoftonline.us, or a stand-in for tests).
//
// The profile comes from the ID token the token endpoint returns (over TLS to Microsoft, so its
// signature need not be checked again: OpenID Connect Core §3.1.3.7). The address in it is
// accepted only where Microsoft vouches for it, because identity finds or creates the account by
// address and a work account's email claim is otherwise whatever its tenant's admin typed:
//   - a personal Microsoft account (the consumers tenant), whose addresses Microsoft verifies;
//   - a work or school account whose token carries xms_edov (the domain owner verified the
//     address). The app registration must add the optional ID-token claims "email" and
//     "xms_edov" for this; without them every work account is refused (ErrUnverifiedEmail).
type Microsoft struct {
	clientID     string
	clientSecret string
	tenant       string
	// login is the authority's base URL; tests point it at a local server.
	login string
}

// ErrUnverifiedEmail: Microsoft did not vouch for the account's address.
var ErrUnverifiedEmail = errors.New("microsoft: the account's email address is not verified by Microsoft")

// consumersTenant is the tenant id of personal Microsoft accounts.
const consumersTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

// NewMicrosoft reads MICROSOFT_CLIENT_ID, MICROSOFT_CLIENT_SECRET and MICROSOFT_TENANT from env.
// As with the other providers, missing credentials make Exchange fail rather than panic.
func NewMicrosoft() *Microsoft {
	return &Microsoft{
		clientID:     os.Getenv("MICROSOFT_CLIENT_ID"),
		clientSecret: os.Getenv("MICROSOFT_CLIENT_SECRET"),
		tenant:       MicrosoftTenant(),
		login:        MicrosoftAuthority(),
	}
}

// MicrosoftAuthority is MICROSOFT_AUTHORITY, or https://login.microsoftonline.com. In production
// (NODE_ENV or APP_ENV) only an https authority is taken: a plain-http one is a test stand-in.
func MicrosoftAuthority() string {
	a := strings.TrimRight(strings.TrimSpace(os.Getenv("MICROSOFT_AUTHORITY")), "/")
	if a != "" && (strings.HasPrefix(a, "https://") || !production()) {
		return a
	}
	if a != "" {
		slog.Warn("identity: MICROSOFT_AUTHORITY is not https and is ignored in production", "authority", a)
	}
	return "https://login.microsoftonline.com"
}

func production() bool {
	for _, k := range []string{"NODE_ENV", "APP_ENV"} {
		if strings.EqualFold(os.Getenv(k), "production") {
			return true
		}
	}
	return false
}

// MicrosoftTenant is MICROSOFT_TENANT, or "common".
func MicrosoftTenant() string {
	if t := strings.TrimSpace(os.Getenv("MICROSOFT_TENANT")); t != "" {
		return t
	}
	return "common"
}

// MicrosoftAuthorizeURL is the authorize endpoint for tenant, at MicrosoftAuthority.
func MicrosoftAuthorizeURL(tenant string) string {
	return MicrosoftAuthority() + "/" + url.PathEscape(tenant) + "/oauth2/v2.0/authorize"
}

func (p *Microsoft) Name() string { return "microsoft" }

func (p *Microsoft) endpoint(name string) string {
	return strings.TrimRight(p.login, "/") + "/" + url.PathEscape(p.tenant) + "/oauth2/v2.0/" + name
}

func (p *Microsoft) Authorize(state, redirectURI string) string {
	return buildAuthorizeURL(p.endpoint("authorize"), p.clientID, redirectURI, "openid email profile", state,
		url.Values{"response_mode": {"query"}})
}

func (p *Microsoft) Exchange(code, redirectURI string) (*Token, error) {
	body := url.Values{}
	body.Set("code", code)
	body.Set("client_id", p.clientID)
	body.Set("client_secret", p.clientSecret)
	body.Set("redirect_uri", redirectURI)
	body.Set("grant_type", "authorization_code")
	body.Set("scope", "openid email profile")
	resp, err := http.Post(p.endpoint("token"), "application/x-www-form-urlencoded", strings.NewReader(body.Encode()))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, errors.New("microsoft: token exchange failed")
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out.IDToken == "" {
		return nil, errors.New("microsoft: no ID token in the response")
	}
	return &Token{
		AccessToken: out.AccessToken, RefreshToken: out.RefreshToken, IDToken: out.IDToken,
		ExpiresIn: out.ExpiresIn, Scope: out.Scope, TokenType: out.TokenType,
	}, nil
}

// Profile can't be read from the access token alone: use ProfileFromToken (ProfileOf does).
func (p *Microsoft) Profile(string) (*Profile, error) {
	return nil, errors.New("microsoft: the profile comes from the ID token (use ProfileOf)")
}

// ProfileFromToken reads the ID token's claims, accepting the address only where Microsoft
// vouches for it (see Microsoft).
func (p *Microsoft) ProfileFromToken(t *Token) (*Profile, error) {
	if t == nil || t.IDToken == "" {
		return nil, errors.New("microsoft: no ID token")
	}
	claims, err := jwtClaims(t.IDToken)
	if err != nil {
		return nil, err
	}
	str := func(k string) string { s, _ := claims[k].(string); return strings.TrimSpace(s) }
	if aud := str("aud"); p.clientID != "" && aud != p.clientID {
		return nil, fmt.Errorf("microsoft: ID token for another app (%s)", aud)
	}
	tid, oid := str("tid"), str("oid")
	if tid == "" || oid == "" {
		return nil, errors.New("microsoft: ID token without tid or oid")
	}
	email := strings.ToLower(str("email"))
	if email == "" && tid == consumersTenant {
		email = strings.ToLower(str("preferred_username")) // a personal account's sign-in address
	}
	if email == "" || !strings.Contains(email, "@") {
		return nil, ErrUnverifiedEmail
	}
	if tid != consumersTenant && !truthy(claims["xms_edov"]) {
		return nil, ErrUnverifiedEmail
	}
	return &Profile{
		ID: tid + ":" + oid, Email: email, Name: str("name"), Username: str("preferred_username"),
		Provider: p.Name(), RawPayload: claims,
	}, nil
}

// jwtClaims decodes a JWT's payload without checking its signature (the caller got it straight
// from the issuer over TLS).
func jwtClaims(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("microsoft: malformed ID token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, fmt.Errorf("microsoft: ID token payload: %w", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, fmt.Errorf("microsoft: ID token payload: %w", err)
	}
	return claims, nil
}

// truthy reads a claim Microsoft sends as true, "true" or "1".
func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	case float64:
		return x == 1
	}
	return false
}
