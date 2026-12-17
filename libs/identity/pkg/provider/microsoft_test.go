package provider

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func idToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(raw) + ".c2ln"
}

func TestMicrosoftProfile(t *testing.T) {
	p := &Microsoft{clientID: "app-1", tenant: "common", login: "https://login.example"}
	work := "72f988bf-86f1-41af-91ab-2d7cd011db47"
	cases := []struct {
		name   string
		claims map[string]any
		email  string
		err    error
	}{
		{"personal account: the sign-in address", map[string]any{"aud": "app-1", "tid": consumersTenant, "oid": "o1", "preferred_username": "Ada@Outlook.com", "name": "Ada"}, "ada@outlook.com", nil},
		{"work account, owner-verified", map[string]any{"aud": "app-1", "tid": work, "oid": "o2", "email": "bo@kudi.ng", "xms_edov": true}, "bo@kudi.ng", nil},
		{"work account, xms_edov as a string", map[string]any{"aud": "app-1", "tid": work, "oid": "o3", "email": "cy@kudi.ng", "xms_edov": "1"}, "cy@kudi.ng", nil},
		{"work account, unverified", map[string]any{"aud": "app-1", "tid": work, "oid": "o4", "email": "ceo@bank.example"}, "", ErrUnverifiedEmail},
		{"work account, verification false", map[string]any{"aud": "app-1", "tid": work, "oid": "o5", "email": "ceo@bank.example", "xms_edov": false}, "", ErrUnverifiedEmail},
		{"work account, no email claim", map[string]any{"aud": "app-1", "tid": work, "oid": "o6", "preferred_username": "di@kudi.ng", "xms_edov": true}, "", ErrUnverifiedEmail},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pr, err := ProfileOf(p, &Token{AccessToken: "at", IDToken: idToken(t, c.claims)})
			if c.err != nil {
				if !errors.Is(err, c.err) {
					t.Fatalf("err = %v, want %v", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if pr.Email != c.email || pr.Provider != "microsoft" || !strings.HasSuffix(pr.ID, ":"+c.claims["oid"].(string)) {
				t.Errorf("profile = %+v", pr)
			}
		})
	}
	if _, err := p.ProfileFromToken(&Token{IDToken: idToken(t, map[string]any{"aud": "other", "tid": consumersTenant, "oid": "o", "email": "a@b.c"})}); err == nil {
		t.Error("an ID token for another app was accepted")
	}
	if _, err := p.ProfileFromToken(&Token{IDToken: "not-a-jwt"}); err == nil {
		t.Error("a malformed ID token was accepted")
	}
}

func TestMicrosoftExchange(t *testing.T) {
	var form url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/organizations/oauth2/v2.0/token" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		form = r.PostForm
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "id_token": "a.b.c", "expires_in": 3600, "token_type": "Bearer"})
	}))
	defer srv.Close()
	p := &Microsoft{clientID: "app-1", clientSecret: "s", tenant: "organizations", login: srv.URL}
	tok, err := p.Exchange("code-1", "https://app.example/cb")
	if err != nil {
		t.Fatal(err)
	}
	if tok.IDToken != "a.b.c" || tok.AccessToken != "at" {
		t.Errorf("token = %+v", tok)
	}
	if form.Get("code") != "code-1" || form.Get("grant_type") != "authorization_code" || form.Get("redirect_uri") != "https://app.example/cb" {
		t.Errorf("form = %v", form)
	}
	u, _ := url.Parse(p.Authorize("st", "https://app.example/cb"))
	if u.Path != "/organizations/oauth2/v2.0/authorize" || u.Query().Get("state") != "st" || u.Query().Get("scope") != "openid email profile" {
		t.Errorf("authorize URL = %s", u)
	}
}

func TestMicrosoftAuthority(t *testing.T) {
	t.Setenv("MICROSOFT_AUTHORITY", "http://localhost:7398/")
	t.Setenv("APP_ENV", "")
	t.Setenv("NODE_ENV", "")
	if got := MicrosoftAuthority(); got != "http://localhost:7398" {
		t.Errorf("a test stand-in outside production: %s", got)
	}
	t.Setenv("APP_ENV", "production")
	if got := MicrosoftAuthority(); got != "https://login.microsoftonline.com" {
		t.Errorf("plain http in production: %s", got)
	}
	t.Setenv("MICROSOFT_AUTHORITY", "https://login.microsoftonline.us")
	if got := MicrosoftAuthorizeURL("common"); got != "https://login.microsoftonline.us/common/oauth2/v2.0/authorize" {
		t.Errorf("a national cloud: %s", got)
	}
}
