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
//   - Where a workspace has an address the browser does not share a session with (its own
//     domain), people sign in at its address here and are handed over (Rules.Handoff).
//   - A session that opens one workspace only (bound) cannot change the
//     account itself: its email, password, second factor or other sessions.
//
// Accounts are shared by all workspaces, so without these a workspace's
// identity provider could sign in as one of its people everywhere they belong.
package entry

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-packages/libs/core/response"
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
	// ProvenPhones: people can add a phone number to their account
	// (/account/phone, not found without this rule), and a code sent by SMS signs
	// in only an account that has proven the number (pkg/phone). It makes no accounts; an unknown number gets the
	// same answers, and no message. A number has one budget of codes and tries,
	// whatever app is named.
	ProvenPhones bool
	// SecondFactor: a workspace whose two-factor requirement (pkg/mfa) covers a
	// person opens only to a session that has passed a second factor, however it
	// was made. Someone who has none yet is told to set one up (ReasonSetup),
	// and may: setting it up counts as having passed it.
	SecondFactor bool
	// Handoff reports whether origin is, now, an address of the workspace that people signed in
	// at its own (Site.Home) may be handed over to. With it set, a sign-in is refused at an
	// address that is Away (AtHome) and arrives there by POST /handoff/start, /approve and
	// /exchange. Nil: people sign in at whatever address they are at.
	Handoff func(ctx context.Context, workspaceID, origin string) (bool, error)
	// HandoffPath is the page, at both addresses, a handover goes through ("/handoff" by default).
	HandoffPath string
	// Across lets someone signed in at one workspace's address, or at the host's own (Own), go on
	// to another of their workspaces without signing in again: that address asks for a handover
	// from the one they are at (POST /handoff/start with from), and gets a session of its own, so
	// no cookie is shared between addresses. It needs Handoff, which must then answer for every
	// workspace's Origin too. What the other workspace asks for still has to be met there, and a
	// session made by one workspace's identity provider goes nowhere else. Signing out of any of
	// these sessions ends them all.
	Across bool
	// Own is the host's own address, for Across; "" when people do not sign in there.
	Own string
}

// FromHost is what a handover from the host's own address (Rules.Own) names as its source.
const FromHost = "host"

// Across reports whether a sign-in can go from one workspace's address to another's.
func Across() bool {
	r := Current()
	return r != nil && r.Across && r.Handoff != nil
}

// SourceOf is the address a handover comes from: a workspace's by its id, or the host's own
// (FromHost). "" when there is none.
func SourceOf(ctx context.Context, from string) string {
	if from == FromHost {
		if r := Current(); r != nil {
			return strings.TrimRight(r.Own, "/")
		}
		return ""
	}
	return OriginOf(ctx, from)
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
	ctx.SetValue(siteKey, siteOf(ctx))
	return nil
}

func siteOf(ctx types.Context) Site {
	r := Current()
	if r == nil || r.Site == nil {
		return Site{}
	}
	c := context.Background()
	if rc, ok := ctx.Request().(interface{ Context() context.Context }); ok {
		c = rc.Context()
	}
	site := r.Site(c)
	site.Origin, site.Home = strings.TrimRight(site.Origin, "/"), strings.TrimRight(site.Home, "/")
	return site
}

// HandoffPage is the page a handover goes through.
func HandoffPage() string {
	if r := Current(); r != nil && r.HandoffPath != "" {
		return r.HandoffPath
	}
	return "/handoff"
}

// ErrElsewhere: people sign in at another address of this workspace.
var ErrElsewhere = errors.New("sign in at your organization's sign-in address")

// AtHome is the middleware of every route that signs someone in, or takes what does (a password,
// a code): under Rules.Handoff it refuses them at an address that is Away, naming the one to use
// (403 sign_in_elsewhere, details.origin). Without that rule it does nothing.
type AtHome struct{}

var _ types.Middleware = (*AtHome)(nil)

func (m *AtHome) Handle(ctx types.Context) error {
	if r := Current(); r == nil || r.Handoff == nil {
		return nil
	}
	site := siteOf(ctx)
	if !site.Away() {
		return nil
	}
	out := response.ErrorDetails("identity", ErrElsewhere.Error(), 403, "sign_in_elsewhere", map[string]any{"origin": site.Home})
	b, err := json.Marshal(out.Data())
	if err != nil {
		return err
	}
	_ = ctx.Response().Write(types.SerialTypeObject, b, out.Code())
	return ErrElsewhere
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
