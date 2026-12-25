package tests

import (
	"strings"
	"testing"

	"github.com/thescaffold/gox-apps/libs/identity/app/auth"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/sso/samltest"
)

// The same rules over SAML: the workspace's address asks, its provider answers, and that
// address alone finishes, for people of the workspace's own domains.
func TestEntry_SAMLSignsInAtTheWorkspacesOwnAddress(t *testing.T) {
	w := entryRig(t)
	idp := samltest.New(t)
	if rep := w.connectSAML(idp, false); rep.code != 200 {
		t.Fatalf("connect: %d %v", rep.code, rep.body)
	}
	u, _ := w.worker("sade")
	site := siteFor(w.ws)
	in := func(email string, from *samltest.IdP) string {
		t.Helper()
		start := decode(t, w.r.ctl.SsoStart(&auth.SsoStartDto{Site: site, ClientId: w.r.client, Challenge: challengeFor(testVerifier)}))
		if start.code != 200 {
			t.Fatalf("start: %d %v", start.code, start.body)
		}
		req, relay, err := samltest.ParseRedirect(start.data()["url"].(string))
		if err != nil {
			t.Fatal(err)
		}
		body, err := from.Response(req, samltest.Options{Email: email})
		if err != nil {
			t.Fatal(err)
		}
		return w.samlPost(w.ws, body, relay)
	}

	code := codeAt(t, in(u.Email, idp), site)
	if rep := w.exchange(site, code, "another browser's secret, 0123456789abcdef", ""); rep.code != 401 {
		t.Fatalf("exchange elsewhere: %d", rep.code)
	}
	ok := w.exchange(site, codeAt(t, in(u.Email, idp), site), testVerifier, "")
	if ok.code != 200 {
		t.Fatalf("exchange: %d %v", ok.code, ok.body)
	}
	if c := tokenClaims(t, ok.data()["accessToken"]); c["sub"] != u.Id || c["workspaceId"] != w.ws || c["bound"] != w.ws {
		t.Fatalf("claims = %v", c)
	}
	if loc := in("someone@elsewhere.test", idp); !strings.HasPrefix(loc, site.Origin+"/signin/sso?error=wrong_domain") {
		t.Fatalf("an address of another domain: %q", loc)
	}
	if loc := in(u.Email, samltest.New(t)); !strings.HasPrefix(loc, site.Origin+"/signin/sso?error=") {
		t.Fatalf("an answer signed by another provider: %q", loc)
	}
	// An address that is not a workspace's has no provider of its own to ask.
	if rep := decode(t, w.r.ctl.SsoStart(&auth.SsoStartDto{Site: entry.Site{Origin: apexSite.Origin}, ClientId: w.r.client, Challenge: challengeFor(testVerifier)})); rep.code == 200 {
		t.Fatal("started with no workspace and no email")
	}
}
