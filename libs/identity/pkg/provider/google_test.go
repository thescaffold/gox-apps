package provider

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// A stand-in for Google's three hosts behind GOOGLE_AUTHORITY: sign-in, token and profile.
func TestGoogleAgainstAuthority(t *testing.T) {
	verified := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			if r.PostForm.Get("code") != "c1" || r.PostForm.Get("client_id") != "gid" {
				w.WriteHeader(400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600})
		case "/v1/userinfo":
			if r.Header.Get("Authorization") != "Bearer at" {
				w.WriteHeader(401)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sub": "g-1", "email": "ada@example.com", "email_verified": verified, "name": "Ada"})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	t.Setenv("GOOGLE_CLIENT_ID", "gid")
	t.Setenv("GOOGLE_CLIENT_SECRET", "gs")
	t.Setenv("GOOGLE_AUTHORITY", srv.URL+"/")
	t.Setenv("APP_ENV", "")
	t.Setenv("NODE_ENV", "")
	g := NewGoogle()

	u, err := url.Parse(g.Authorize("st", "http://app/cb"))
	if err != nil || !strings.HasPrefix(u.String(), srv.URL+"/o/oauth2/v2/auth?") || u.Query().Get("state") != "st" {
		t.Fatalf("authorize URL = %s", u)
	}
	tok, err := g.Exchange("c1", "http://app/cb")
	if err != nil || tok.AccessToken != "at" {
		t.Fatalf("exchange: %v %+v", err, tok)
	}
	p, err := g.Profile(tok.AccessToken)
	if err != nil || p.Email != "ada@example.com" || p.ID != "g-1" {
		t.Fatalf("profile: %v %+v", err, p)
	}
	verified = false
	if _, err := g.Profile(tok.AccessToken); !errors.Is(err, ErrGoogleUnverifiedEmail) {
		t.Fatalf("unverified address: %v", err)
	}
}

// Production takes only an https authority; otherwise Google's own hosts.
func TestGoogleAuthorityProduction(t *testing.T) {
	t.Setenv("NODE_ENV", "")
	t.Setenv("APP_ENV", "production")
	t.Setenv("GOOGLE_AUTHORITY", "http://localhost:7399")
	if a := GoogleAuthority(); a != "" {
		t.Fatalf("plain-http authority in production = %q", a)
	}
	if got := NewGoogle().Authorize("s", "https://app/cb"); !strings.HasPrefix(got, "https://accounts.google.com/o/oauth2/v2/auth?") {
		t.Fatalf("authorize URL = %s", got)
	}
	t.Setenv("GOOGLE_AUTHORITY", "https://google.stand-in.example")
	if a := GoogleAuthority(); a != "https://google.stand-in.example" {
		t.Fatalf("https authority = %q", a)
	}
}
