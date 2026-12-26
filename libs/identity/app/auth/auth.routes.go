package auth

import (
	"github.com/awesome-goose/goose/modules/router"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/entry"
)

// ROUTES mirrors the auth-surface subset of TS app.controller.ts (there is
// no path prefix there — @Controller() at :101) — mounted under
// apps/identity by identity/app.module.go, so e.g. Login resolves to
// apps/identity/login.
var ROUTES = router.ForRoutes(
	router.Post("/oauth/web/initiate", []any{AuthController{}, "OAuthWebInitiate"}),
	router.Post("/oauth/server/initiate", []any{AuthController{}, "OAuthServerInitiate"}),
	router.Post("/oauth/device/initiate", []any{AuthController{}, "OAuthDeviceInitiate"}),
	router.Post("/oauth/server/auth-code", []any{AuthController{}, "OAuthAuthCode"}, RequireOwnSignIn()...),
	router.Post("/oauth/web/access-token", []any{AuthController{}, "OAuthAccessToken"}),
	router.Post("/oauth/server/access-token", []any{AuthController{}, "OAuthAccessToken"}),
	router.Post("/oauth/device/access-token", []any{AuthController{}, "OAuthAccessToken"}),
	// A proof-of-work challenge for the sign-up and code forms (pow.go).
	router.Post("/pow/challenge", []any{AuthController{}, "PowChallenge"}, requestInfo()...),
	router.Post("/initiate", []any{AuthController{}, "Initiate"}, signIn()...),
	router.Post("/verify", []any{AuthController{}, "Verify"}, signIn()...),
	router.Post("/secret", []any{AuthController{}, "Secret"}, signIn()...),
	router.Post("/login", []any{AuthController{}, "Login"}, signIn()...),
	// A username and PIN, at the workspace's own address (pkg/username, username.go).
	router.Get("/username/available", []any{AuthController{}, "UsernameAvailable"}, requestInfo()...),
	router.Post("/username/login", []any{AuthController{}, "UsernameLogin"}, signIn()...),
	router.Post("/username/pin", []any{AuthController{}, "UsernameFirstPIN"}, signIn()...),
	router.Post("/username/pin/change", []any{AuthController{}, "UsernameChangePIN"}, append(requireUser(), &entry.AtHome{})...),
	router.Get("/username", []any{AuthController{}, "UsernameShow"}, requireUser()...),
	// an email invitation accepted by someone with no account yet (invitation.AllowSignUp)
	router.Post("/invitations/register", []any{AuthController{}, "InvitationRegister"}, signIn()...),
	// A native app's way to stay signed in: refresh token in, new access token out.
	router.Post("/refresh", []any{AuthController{}, "Refresh"}),
	// Passwordless sign-in: ask for a code, verify it, get tokens (creates the account on first use).
	router.Post("/otp", []any{AuthController{}, "OtpRequest"}, signIn()...),
	router.Post("/otp/verify", []any{AuthController{}, "OtpVerify"}, signIn()...),
	// Enterprise single sign-on (OpenID Connect). start/callback/exchange are
	// the browser flow and carry no session; connection is the admin's.
	router.Post("/sso/discover", []any{AuthController{}, "SsoDiscover"}, requestInfo()...),
	router.Post("/sso/start", []any{AuthController{}, "SsoStart"}, signIn()...),
	router.Get("/sso/callback", []any{AuthController{}, "SsoCallback"}),
	router.Post("/sso/exchange", []any{AuthController{}, "SsoExchange"}, requestInfo()...),
	// A sign-in handed over to a workspace's other address (handoff.go; entry.Rules.Handoff).
	router.Post("/handoff/start", []any{AuthController{}, "HandoffStart"}, requestInfo()...),
	router.Post("/handoff/approve", []any{AuthController{}, "HandoffApprove"}, append(requireUser(), &entry.FindSite{})...),
	router.Post("/handoff/link", []any{AuthController{}, "HandoffLink"}, append(requireUser(), &entry.FindSite{})...),
	router.Post("/handoff/exchange", []any{AuthController{}, "HandoffExchange"}, requestInfo()...),
	router.Get("/sso/saml/:workspace", []any{AuthController{}, "SsoSamlMetadata"}),
	router.Post("/sso/saml/:workspace/acs", []any{AuthController{}, "SsoSamlAcs"}),
	router.Get("/sso/saml/:workspace/slo", []any{AuthController{}, "SsoSamlSlo"}),
	router.Post("/sso/recovery/start", []any{AuthController{}, "SsoRecoveryStart"}),
	router.Post("/sso/recovery/verify", []any{AuthController{}, "SsoRecoveryVerify"}),
	router.Get("/sso/connection", []any{AuthController{}, "SsoGetConnection"}, requireUser()...),
	router.Put("/sso/connection", []any{AuthController{}, "SsoPutConnection"}, requireUser()...),
	router.Delete("/sso/connection", []any{AuthController{}, "SsoDeleteConnection"}, requireUser()...),
	router.Post("/sso/connection/sp-key", []any{AuthController{}, "SsoSpKey"}, requireUser()...),
	router.Post("/secret/change", []any{AuthController{}, "ChangeSecret"}, RequireOwnSignIn()...),
	// an initial password (pkg/account) changed with POST /login's change ticket, then signed in
	router.Post("/secret/initial", []any{AuthController{}, "InitialSecret"}, signIn()...),
	// Two-factor sign-in (U-S20, mfa.go): the second step, then the person's own setup and the policy.
	router.Post("/mfa/verify", []any{AuthController{}, "MfaVerify"}, requestInfo()...),
	router.Post("/mfa/verify/key", []any{AuthController{}, "MfaKeyOptions"}),
	router.Get("/mfa", []any{AuthController{}, "MfaStatus"}, requireUser()...),
	router.Post("/mfa/challenge", []any{AuthController{}, "MfaStepUp"}, requireUser()...),
	router.Post("/mfa/reauth", []any{AuthController{}, "MfaReauth"}, requireUser()...),
	router.Post("/mfa/totp", []any{AuthController{}, "MfaTotpStart"}, requireUser()...),
	router.Post("/mfa/totp/confirm", []any{AuthController{}, "MfaTotpConfirm"}, requireUser()...),
	router.Post("/mfa/keys", []any{AuthController{}, "MfaKeyStart"}, requireUser()...),
	router.Post("/mfa/keys/confirm", []any{AuthController{}, "MfaKeyConfirm"}, requireUser()...),
	router.Post("/mfa/factors/:id/remove", []any{AuthController{}, "MfaRemove"}, requireUser()...),
	router.Post("/mfa/recovery", []any{AuthController{}, "MfaRecovery"}, requireUser()...),
	router.Get("/mfa/policy", []any{AuthController{}, "MfaPolicy"}, requireUser()...),
	router.Put("/mfa/policy", []any{AuthController{}, "MfaSetPolicy"}, requireUser()...),
	router.Get("/my/workspaces", []any{AuthController{}, "MyWorkspaces"}, requireUser()...),
	router.Post("/my/workspaces", []any{AuthController{}, "CreateMyWorkspace"}, RequireOwnSignIn()...),
	router.Patch("/my/workspaces/:id", []any{AuthController{}, "UpdateMyWorkspace"}, requireUser()...),
	router.Post("/account/close", []any{AuthController{}, "CloseAccount"}, RequireOwnSignIn()...),
	router.Delete("/account", []any{AuthController{}, "CloseAccount"}, RequireOwnSignIn()...),
	// A data export behind a fresh second factor and a single-use 24 h link (export.go).
	router.Post("/account/export", []any{AuthController{}, "RequestExport"}, RequireOwnSignIn()...),
	router.Get("/account/exports", []any{AuthController{}, "Exports"}, RequireOwnSignIn()...),
	router.Get("/account/export/download", []any{AuthController{}, "DownloadExport"}, requestInfo()...),
	// The legal documents in force (open), and a person's own acceptances (legal.go).
	router.Get("/legal", []any{AuthController{}, "LegalDocuments"}),
	router.Get("/legal/status", []any{AuthController{}, "LegalStatus"}, requireUser()...),
	router.Post("/legal/accept", []any{AuthController{}, "AcceptLegal"}, requireUser()...),
	// A person renames themself, and changes their sign-in email once a code sent to the new
	// address is entered (account_email.go).
	router.Patch("/account", []any{AuthController{}, "UpdateAccount"}, requireUser()...),
	router.Post("/account/email", []any{AuthController{}, "EmailChangeStart"}, RequireOwnSignIn()...),
	router.Post("/account/email/verify", []any{AuthController{}, "EmailChangeVerify"}, RequireOwnSignIn()...),
	// The phone number a person signs in with, once a code sent to it is entered (account_phone.go).
	router.Get("/account/phone", []any{AuthController{}, "PhoneShow"}, RequireOwnSignIn()...),
	router.Post("/account/phone", []any{AuthController{}, "PhoneStart"}, RequireOwnSignIn()...),
	router.Post("/account/phone/verify", []any{AuthController{}, "PhoneVerify"}, RequireOwnSignIn()...),
	router.Delete("/account/phone", []any{AuthController{}, "PhoneRemove"}, RequireOwnSignIn()...),
	router.Post("/switch", []any{AuthController{}, "SwitchWorkspace"}, requireUser()...),
	router.Post("/reset-secret/initiate", []any{AuthController{}, "ResetSecretInitiate"}, signIn()...),
	router.Post("/reset-secret/verify", []any{AuthController{}, "ResetSecretVerify"}, signIn()...),
	router.Post("/reset-secret/update", []any{AuthController{}, "ResetSecretUpdate"}, signIn()...),
	// PLAN M1-40: the browser shell's device surface.
	router.Get("/sessions", []any{AuthController{}, "Sessions"}, requestInfo()...),
	// Account › Sessions (V0-15): one's own device sessions on every device.
	router.Get("/account/sessions", []any{AuthController{}, "AccountSessions"}, RequireOwnSignIn()...),
	router.Post("/account/sessions/revoke-others", []any{AuthController{}, "AccountSessionsRevokeOthers"}, RequireOwnSignIn()...),
	router.Delete("/account/sessions/:id", []any{AuthController{}, "AccountSessionRevoke"}, RequireOwnSignIn()...),
	router.Post("/logout", []any{AuthController{}, "Logout"}, optionalUser()...),
	router.Get("/user-clients", []any{AuthController{}, "UserClients"}, requireUser()...),
	router.Post("/client-log/register", []any{AuthController{}, "RegisterClientLog"}, requireUser()...),
	router.Get("/attributes", []any{AuthController{}, "Attributes"}, requireUser()...),
	router.Patch("/attributes/:type", []any{AuthController{}, "UpdateAttribute"}, requireUser()...),
)
