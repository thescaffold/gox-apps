// Package entry decides which workspace a session may open, for a host that
// serves each workspace at its own address (acme.example.com). It is off
// until the host calls Use.
//
// With rules in force:
//
//   - A sign-in knows the workspace whose address the request came to (Site),
//     so single sign-on uses that workspace's own connection and comes back
//     to that address.
//   - Every token for a workspace is checked when it is minted: a session made
//     by one workspace's identity provider opens that workspace and no other;
//     a workspace that requires single sign-on, or a second factor, is opened
//     only by a session that has it. A person who may not open a workspace is
//     still signed in, and is told why (Reason).
//   - A session that opens one workspace only (bound) cannot change the
//     account itself: its email, password, second factor or other sessions.
//
// Accounts are shared by all workspaces, so without these a workspace's
// identity provider could sign in as one of its people everywhere they belong.
package entry

import (
	"context"
	"strings"
	"sync"

	"github.com/awesome-goose/goose/types"
)

// Reasons a session may not open a workspace: the codes clients match.
const (
	// ReasonSSO: the workspace requires single sign-on for this address.
	ReasonSSO = "sso_required"
	// ReasonBound: the session was made for another workspace.
	ReasonBound = "other_workspace"
	// ReasonSetup: the workspace requires a second factor and the person has none.
	ReasonSetup = "second_factor_setup"
	// ReasonSecond: the workspace requires a second factor, which this session has not passed.
	ReasonSecond = "second_factor_required"
)

// Site is the address a request came to.
type Site struct {
	// WorkspaceID is the workspace the address belongs to, or "" for the host's own.
	WorkspaceID string
	// Origin is the address as the browser sees it ("https://acme.example.com").
	Origin string
	// Home is where this workspace's people sign in when that is not Origin (an
	// address on the workspace's own domain, say); "" when it is.
	Home string
}

// Away reports whether people sign in at another address than this one.
func (s Site) Away() bool { return s.Home != "" && s.Home != s.Origin }

// Rules is what a host provides.
type Rules struct {
	// Site finds the address a request came to, from what the host's own HTTP
	// layer put on its context. Never build it from the raw Host header: the
	// origin is where people are sent back to.
	Site func(ctx context.Context) Site
	// Origin is the address of a workspace, or "" when it has none.
	Origin func(ctx context.Context, workspaceID string) string
	// SSOPath is the page single sign-on comes back to when the request names
	// none ("/sso/complete" by default).
	SSOPath string
	// ProvenPhones: a code sent by SMS signs in only an account that has proven
	// the number (pkg/phone). It makes no accounts; an unknown number gets the
	// same answers, and no message. A number has one budget of codes and tries,
	// whatever app is named.
	ProvenPhones bool
	// SecondFactor: a workspace whose two-factor requirement (pkg/mfa) covers a
	// person opens only to a session that has passed a second factor, however it
	// was made. Someone who has none yet is told to set one up (ReasonSetup),
	// and may: setting it up counts as having passed it.
	SecondFactor bool
}

var (
	mu    sync.RWMutex
	rules *Rules
)

// Use puts r in force; nil turns the rules off.
func Use(r *Rules) {
	mu.Lock()
	rules = r
	mu.Unlock()
}

// Current is the rules in force, or nil.
func Current() *Rules {
	mu.RLock()
	defer mu.RUnlock()
	return rules
}

// On reports whether rules are in force.
func On() bool { return Current() != nil }

// OriginOf is a workspace's address, or "".
func OriginOf(ctx context.Context, workspaceID string) string {
	r := Current()
	if r == nil || r.Origin == nil || workspaceID == "" {
		return ""
	}
	return strings.TrimRight(r.Origin(ctx, workspaceID), "/")
}

// siteKey names the Site in a request's context; it is the `context:"site"` DTO tag.
const siteKey = "site"

// FindSite is the middleware that gives a route's DTO its Site. Without rules
// the Site is empty.
type FindSite struct{}

var _ types.Middleware = (*FindSite)(nil)

func (m *FindSite) Handle(ctx types.Context) error {
	site := Site{}
	if r := Current(); r != nil && r.Site != nil {
		c := context.Background()
		if rc, ok := ctx.Request().(interface{ Context() context.Context }); ok {
			c = rc.Context()
		}
		site = r.Site(c)
		site.Origin, site.Home = strings.TrimRight(site.Origin, "/"), strings.TrimRight(site.Home, "/")
	}
	ctx.SetValue(siteKey, site)
	return nil
}

// Refusal is a workspace a session may not open.
type Refusal struct {
	WorkspaceID string
	Reason      string
}

func (r *Refusal) Error() string { return Message(r.Reason) }

// Message says what a person can do about a reason.
func Message(reason string) string {
	switch reason {
	case ReasonSSO:
		return "this organization requires single sign-on; sign in with it to continue"
	case ReasonSetup:
		return "this organization requires two-factor authentication for your role; set it up to continue"
	case ReasonSecond:
		return "this organization requires two-factor authentication; confirm your second factor to continue"
	}
	return "this sign-in is for another organization; sign in again to open this one"
}
