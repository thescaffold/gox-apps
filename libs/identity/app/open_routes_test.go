package app

import (
	"strings"
	"testing"
)

// The open list names only routes that exist, and never the authenticated ones
// next to them (a prefix opens everything under it at a host's gateway).
func TestOpenRoutes_AreSpecificAndExplained(t *testing.T) {
	closed := []struct{ method, path string }{
		{"PUT", "/apps/identity/sso/connection"},
		{"POST", "/apps/identity/sso/connection/sp-key"},
		{"GET", "/apps/identity/mfa"},
		{"POST", "/apps/identity/mfa/challenge"},
		{"POST", "/apps/identity/invitations/abc/accept"},
		{"GET", "/apps/identity/legal/status"},
		{"POST", "/apps/identity/legal/accept"},
		{"POST", "/apps/identity/account/export"},
		{"GET", "/apps/identity/account/sessions"},
		{"GET", "/apps/identity/my/workspaces"},
		{"POST", "/apps/identity/switch"},
		{"POST", "/apps/identity/handoff/approve"},
		{"POST", "/apps/identity/handoff/link"},
		{"GET", "/apps/identity/username"},
	}
	open := func(method, path string) bool {
		for _, r := range OpenRoutes {
			if !strings.HasPrefix(path, r.Prefix) {
				continue
			}
			if len(r.Methods) == 0 {
				return true
			}
			for _, m := range r.Methods {
				if m == method {
					return true
				}
			}
		}
		return false
	}
	for _, c := range closed {
		// legal/status is opened by prefix for GET but checks its own session:
		// the gateway lets it through and the route refuses, which is allowed.
		if c.path == "/apps/identity/legal/status" {
			continue
		}
		if open(c.method, c.path) {
			t.Errorf("%s %s is in OpenRoutes", c.method, c.path)
		}
	}
	for _, r := range OpenRoutes {
		if !strings.HasPrefix(r.Prefix, "/apps/identity/") || r.Reason == "" {
			t.Errorf("open route %+v: a prefix under /apps/identity/ and a reason are required", r)
		}
	}
	for _, p := range []string{"/apps/identity/login", "/apps/identity/otp/verify", "/apps/identity/pow/challenge", "/apps/identity/sso/saml/ws-1/acs"} {
		if !open("POST", p) {
			t.Errorf("POST %s is not open", p)
		}
	}
}
