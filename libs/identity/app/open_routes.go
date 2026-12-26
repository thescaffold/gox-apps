package app

import "net/http"

// OpenRoute is a route of identity's that needs no session, for a host whose
// gateway refuses unauthenticated requests by default: every request whose
// path starts with Prefix (and whose method is one of Methods, or any when
// none are named) may pass without a token. Each one is an unauthenticated
// attack surface, so Reason says why it must be open.
type OpenRoute struct {
	Prefix  string
	Methods []string
	Reason  string
}

var (
	get  = []string{http.MethodGet}
	post = []string{http.MethodPost}
)

// OpenRoutes are identity's open routes as mounted under /apps/identity. A
// route that needs a session checks it itself as well; this list only tells
// a host's gateway what to let through.
var OpenRoutes = []OpenRoute{
	{Prefix: "/apps/identity/login", Methods: post, Reason: "password sign-in"},
	{Prefix: "/apps/identity/username/available", Methods: get, Reason: "whether this address signs people in with a username"},
	{Prefix: "/apps/identity/username/login", Methods: post, Reason: "sign-in with a username and PIN"},
	{Prefix: "/apps/identity/username/pin", Methods: post, Reason: "the person's own PIN in place of the one given, with the login's ticket; /username/pin/change checks its own session"},
	{Prefix: "/apps/identity/initiate", Methods: post, Reason: "sign-up: the code to the address"},
	{Prefix: "/apps/identity/verify", Methods: post, Reason: "sign-up: the code"},
	{Prefix: "/apps/identity/secret", Methods: post, Reason: "sign-up: the password (/secret), and an initial password changed with POST /login's ticket (/secret/initial); /secret/change checks its own session"},
	{Prefix: "/apps/identity/otp", Methods: post, Reason: "passwordless sign-in: the code and its answer"},
	{Prefix: "/apps/identity/pow/challenge", Methods: post, Reason: "the proof of work sign-up and code forms solve"},
	{Prefix: "/apps/identity/reset-secret/", Methods: post, Reason: "password reset"},
	{Prefix: "/apps/identity/mfa/verify", Methods: post, Reason: "the second sign-in step: the challenge is the credential"},
	{Prefix: "/apps/identity/refresh", Methods: post, Reason: "the refresh token is the credential"},
	{Prefix: "/apps/identity/logout", Methods: post, Reason: "signing out from the sign-in screens, with the device cookie only"},
	{Prefix: "/apps/identity/sessions", Methods: get, Reason: "the browser re-mints its token from the device cookie"},
	{Prefix: "/apps/identity/oauth/", Reason: "the apps' own client handshake with identity; /oauth/server/auth-code checks its own session"},
	{Prefix: "/apps/identity/provider/providers", Methods: get, Reason: "the sign-in providers offered"},
	{Prefix: "/apps/identity/provider/", Methods: post, Reason: "sign-in through a provider (/provider/:provider/authorize)"},
	{Prefix: "/apps/identity/sso/discover", Methods: post, Reason: "single sign-on: which connection an address uses"},
	{Prefix: "/apps/identity/sso/start", Methods: post, Reason: "single sign-on: the redirect to the identity provider"},
	{Prefix: "/apps/identity/sso/callback", Methods: get, Reason: "single sign-on: the OpenID Connect callback"},
	{Prefix: "/apps/identity/sso/exchange", Methods: post, Reason: "single sign-on: the one-use result for tokens"},
	{Prefix: "/apps/identity/handoff/start", Methods: post, Reason: "a sign-in handed over to a workspace's other address: asking for it"},
	{Prefix: "/apps/identity/handoff/exchange", Methods: post, Reason: "a sign-in handed over: the one-use code and the browser's secret are the credential"},
	{Prefix: "/apps/identity/sso/saml/", Reason: "SAML metadata, assertion consumer and single logout: the identity provider calls them"},
	{Prefix: "/apps/identity/sso/recovery/", Methods: post, Reason: "single sign-on recovery by DNS"},
	{Prefix: "/apps/identity/invitations/", Methods: get, Reason: "an invitation's details: the token is the credential; accepting needs a session"},
	{Prefix: "/apps/identity/invitations/register", Methods: post, Reason: "joining from an invitation with a new account: the token is the credential"},
	{Prefix: "/apps/identity/legal", Methods: get, Reason: "the legal documents in force, for the sign-up form; /legal/status checks its own session"},
	{Prefix: "/apps/identity/account/export/download", Methods: get, Reason: "a data export's single-use link: the token is the credential"},
}
