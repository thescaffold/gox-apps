# identity

Go/Goose microservice for authentication, authorisation, and user/workspace management.

## Overview

`identity` is the auth backbone of the platform. It manages users, clients, workspaces, roles, permissions, devices, sessions, invites, OAuth providers, and tokens. The `pkg/auth` sub-package provides a full `AuthService` supporting Bearer (JWT), Basic, API Token, and HMAC authentication, plus role/permission resolution.

## Endpoints

### Auth (`pkg/auth`)

| Method | Path | Description |
|--------|------|-------------|
| POST | `/auth/login` | Password login → access + refresh tokens |
| POST | `/auth/logout` | Invalidate refresh token by ID |
| POST | `/auth/refresh` | Exchange refresh token for a new access token |
| GET | `/auth/me` | Return current user claims (requires Bearer token) |
| GET | `/oauth/:provider` | OAuth redirect |
| GET | `/oauth/:provider/callback` | OAuth callback |

### Core CRUD

| Path | Entities |
|------|----------|
| `/attributes` | Attribute |
| `/clients`, `/clientlogs` | Client, ClientLog |
| `/devices`, `/devicelogs`, `/devicesessions` | Device, DeviceLog, DeviceSession |
| `/invites` | Invite |
| `/permissions`, `/permissiontypes` | Permission, PermissionType |
| `/providers`, `/providerlog` | Provider, ProviderLog |
| `/roles`, `/roletypes` | Role, RoleType |
| `/tokens` | Token |
| `/users` | User |
| `/userclientworkspaces` | UserClientWorkspace |
| `/workspaces` | Workspace |

## Auth Methods

| Method | Header | Description |
|--------|--------|-------------|
| Bearer | `Authorization: Bearer <jwt>` | JWT verification |
| Basic | `Authorization: Basic <base64(email:password)>` | Password auth |
| Token | `Authorization: Token <api-token>` | Stored API token |
| HMAC | `Authorization: hmac <signature>` | HMAC signature (for internal service calls) |

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `JWT_SECRET` | `changeme` | JWT signing secret |
| `HMAC_KEY` | `changeme-hmac` | HMAC signing key |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | — | Google sign-in (offered once the client id is set) |
| `MICROSOFT_CLIENT_ID`, `MICROSOFT_CLIENT_SECRET` | — | Microsoft sign-in, personal and work or school accounts (offered once the client id is set) |
| `MICROSOFT_TENANT` | `common` | `organizations`, `consumers` or a tenant id narrows who can sign in |

### Microsoft sign-in and verified addresses

Identity finds or creates the account by email address, and a work account's `email` claim is whatever its tenant's admin entered. So `pkg/provider/microsoft.go` reads the profile from the ID token (`provider.ProfileOf`, a `TokenProfiler`) and accepts the address only where Microsoft vouches for it: a personal account (the consumers tenant), or a work or school account whose token carries `xms_edov` (the domain owner verified it). In the app registration, add the optional ID-token claims `email` and `xms_edov`; without them every work account is refused with "Microsoft hasn't verified this account's email address".

## Module

```go
import "github.com/thescaffold/gox-apps/libs/identity/app"
import authpkg "github.com/thescaffold/gox-apps/libs/identity/pkg"

// Full app
app.AppModule{}

// Auth-only (for services that only need the auth endpoints)
authpkg.AuthModule{}
```

## Development

```bash
go build ./...
# the integration tests need a scratch Postgres database (they skip without one)
IDENTITY_TEST_DB_URL="postgres://postgres@127.0.0.1:5432/identity_test?sslmode=disable" go test ./...
```

## RBAC writes

Role and permission writes need a platform admin: the role-type, permission-type and permission tables are global, so a workspace owner who wrote them would reach every tenant. A console that still edits roles as a workspace owner or admin (never platform roles) sets `IDENTITY_RBAC_STRICT=false`. See `pkg/rbac`.

## API keys belong to their holder

`/keys` works on the keys it issues (those with `IDENTITY_KEY_BRAND`). A person lists, revokes and rotates their own. Owners and admins (`org.tokens.manage`) also list and revoke other people's keys in the workspace, never rotate them, so nobody sees a secret of someone else's key. Keys a host issues under another brand (its machine credentials) are its own to manage.

## API keys expire (`IDENTITY_KEY_EXPIRY_REQUIRED`)

With `IDENTITY_KEY_EXPIRY_REQUIRED=true`, `POST /keys` refuses a key with no `expires_in_seconds`, or one past the workspace's maximum, with 422 (`expiry_required`, `expiry_too_long`; `details.maxDays`). The maximum is a year unless an owner or admin (`org.security.manage`) sets a shorter one with `PUT /keys/policy {maxDays}` (1 to 365); `GET /keys/policy` reads it. A rotated key lives as long as the one it replaces, within the maximum. A host issuing keys itself sets `apikey.Service.MaxTTL` (`apikey.WorkspaceMaxTTL(db)`). Without the setting nothing changes.

## Account

`PATCH /account {name}` renames the signed-in person. `POST /account/email {email}` sends a code to the new address; `POST /account/email/verify {email, code}` changes the sign-in email and tells the old address (templates `email-change` and `email-changed`). The time zone stays editable through `PATCH /attributes/preference`; country and currency are set once.

Sign-in, sign-up and passwordless routes refuse a missing `clientId` (400), and a session without one cannot create a workspace. An owner switches into their workspace from any client: the owner membership is recorded for that client.

## Security keys at many addresses (`mfa.SetKeys`)

`WEBAUTHN_RP_ID` and `WEBAUTHN_ORIGINS` name the domain keys belong to and the addresses they may be used at. A host with an address per workspace gives its own instead: `mfa.SetKeys(keys)`, with `mfa.NewKeys(mfa.KeysConfig{RPID: "example.com", Origins, AllowOrigin})`, where `AllowOrigin` accepts any address the host serves under that domain. A key can never be used at an address outside its domain (a browser refuses), so people sign in under it.

## A username and a PIN (`pkg/username`)

For people who have no email address or phone, children at a school say. Off until the host calls `username.Use(&username.Rules{...})`; it also needs workspaces with addresses of their own (`pkg/entry`) and `IDENTITY_ABUSE_CONTROL=true`. Without all three the routes are 404.

- **The account belongs to its workspace.** The host's own screens make it (`Service.Create`, with a seat, inside the host's transaction), give its PIN out (`Prepare`, `GivePIN`; with `Ready.IfStill` only to somebody whose PIN has not changed since), rename it (`Rename`), bring it back after a removal (`Seat`), and turn it into an ordinary account with the same id once the person has proven an address or a number (`Leave`). Identity has no routes for these: who may call them, and the record of it, are the host's.
- **Usernames** are one within a workspace, 3 to 40 letters, digits, dots, hyphens and underscores, and work at that workspace's address only. `FromName` makes one of a name; `Create` adds a number when it is taken.
- **PINs** given out are six random digits, never an obvious one, shown once and good for 30 days. They are kept as a bcrypt hash keyed with `IDENTITY_PIN_KEY` (else `IDENTITY_TOKEN_KEY`): six digits are found in no time from a plain hash. Changing the key means giving out new PINs. The person's own PIN has 6 to 12 digits and may be no run, repetition or date.
- **Signing in:** `POST /username/login {username, pin, clientId, remember}` (and a solved proof of work where that is required). With a PIN given out it answers **403** `pin_change_required` and `details.changeTicket`; `POST /username/pin {changeTicket, pin}` sets the person's own and signs them in. `POST /username/pin/change {pin, newPin}` is for later, `GET /username` the caller's own username, and `GET /username/available` says whether the sign-in page should offer it. Every failure is the same **401** `username_wrong`, and takes as long.
- **The session** opens that workspace only, cannot change the account (`own_sign_in_required`), carries over to the workspace's own domain (`Rules.Handoff`), and lasts 12 hours, or as long as any other with `remember`. On a browser that several people share, whoever signs in with a username ends the sessions the others had with theirs.
- **Wrong tries** (**429** `locked`) count against whoever makes them. A browser the person has used before has tries of its own that nobody else can use up: 5 in 15 minutes, 30 a day. Any other try counts twice.
  - *For the username:* 10 an hour from an address (or 5 in 15 minutes on a browser known at the workspace, a shared phone), and 50 a day in all. A network of the workspace has that day's count to itself, so tries from outside never reach it; everywhere else is counted together, 20 a day at most from one address. Out of these, a try is refused.
  - *With all other usernames:* 200 an hour from an address, or 60 on a known browser and 400 on all of those at one address; and in a day 500 from strangers, 1,000 from known browsers elsewhere, 2,000 in each network of the workspace. Anyone could use these up with made-up names, so they refuse nobody by themselves: from then on each username has 10 tries a day left (3 from one address, outside the workspace's networks).

  Limits by address are multiplied by `IDENTITY_IP_LIMIT_FACTOR`, and an IPv6 address counts as its /64. A network is the workspace's once PINs were given out there (`Limits.KnowNetwork`, which also starts its shared counts again) or ten people signed in there. One account makes at most 5 browsers known a day. A new PIN starts a person's count again. What is left: somebody who goes through a class name by name can use up its tries for browsers those people never used, from one address at that address, and from several for everywhere outside the workspace's networks. The numbers are in `pkg/username/limits.go`.
- **People who manage nothing.** A seat of owner or admin is refused. `Rules.May` says who else may not, and is asked at every sign-in; `HeldBy` finds, in an `org.ChangeObserver`, whether a change would give someone with a username a role that manages something, so that the host can refuse it.
- **Single sign-on and two-factor rules.** A workspace's single sign-on is required of addresses at its domains; an account with no address is none of them, so it keeps working. A two-factor requirement covers these accounts like any other. A new PIN also takes their second factor away. An authenticator app or a passkey names such an account by its username.
- **No email address:** `IdentityUsers.email` is `''` and `type` is `username`. The unique index on email leaves `''` out.

## A phone number to sign in with (`pkg/phone`)

Only where the host turns it on (`entry.Rules.ProvenPhones`, below); elsewhere these routes are 404. `POST /account/phone {phone}` sends a code by SMS (key `phone-verification`), and `POST /account/phone/verify {phone, code}` makes the number the caller's, in place of the one they had; `GET` and `DELETE /account/phone` read and remove it. Numbers are kept in E.164 form (`otp.Normalize`; Nigerian national numbers are accepted). A number belongs to one account: someone who proves another account's number gets **409** `phone_taken`. A person is sent five codes an hour (with `IDENTITY_ABUSE_CONTROL`), and each change is told to their email (`phone-changed`). A code by SMS is a first step only: an account with a second factor is still asked for it.

## Accounts made for someone (`pkg/account`)

A product's administrator (a reseller's API) makes accounts and workspaces on someone's behalf, server-side: `account.New(db).CreateWithInitialPassword(ctx, name, email)` returns the account and a 20-character initial password, once (only its hash is kept); `ResetToInitialPassword(ctx, userID)` issues a new one; `CreateWorkspace(ctx, ownerID, clientID, name, handle, region)` and `AddToWorkspace(ctx, ws, userID, role)` (a seat role below owner) do what `POST /my/workspaces` and an accepted invitation do.

An initial password is changed at the first sign-in. While the account carries the attribute `password_change_required`, `POST /login` with the password issues no session: it answers **403** with the code **`password_change_required`** and `details.changeTicket` (valid 15 minutes, signed with `JWT_SECRET`, tied to that password so it works once). `POST /secret/initial {changeTicket, secret}` sets the person's own password, clears the flag and signs them in as `/login` does (a second step first when they have one). A password reset through the mailbox also clears it. The attribute is reserved: `PATCH /attributes` can neither set nor remove it. Other sign-in methods (emailed code, providers, SSO) aren't affected.

## Sessions (`/account/sessions`)

A person lists their own device sessions on every device with `GET /account/sessions` (browser and OS from the device's user agent, address, place, last use, `current` for this one) and signs one out with `DELETE /account/sessions/:id`, or every one but this with `POST /account/sessions/revoke-others`. Someone else's session is 404. Every token a sign-in or a device re-mint issues names its session (`sid`), and `revocation.Check` refuses it once the session is signed out, so it ends at once; a refreshed token keeps its `sid`. Sign-in routes record the client's address (`ntxctx.RequestInfo`: set `TRUSTED_PROXIES` behind a proxy); `auth.SetPlaceResolver(func(ip) string)` names its place (without one the list shows the address).

## How the second step was passed (`amr`, `auth_time`, `POST /mfa/reauth`)

A session records how and when it last passed its second sign-in step, and every token minted for it (sign-in, refresh, switch, device re-mint) carries them: `amr` (`["otp"]` for an authenticator app, `["webauthn"]` for a security key, `["recovery"]` for a recovery code) and `auth_time` (Unix seconds). A sign-in without a second step clears them. A host that wants a recent factor of a kind (Octopus's back office wants a security key every 8 hours, and within 5 minutes before a destructive action) reads the claims and, when they fall short, sends the person through `POST /mfa/challenge` (and `POST /mfa/verify/key` for a key's options), then `POST /mfa/reauth` with the proof (`code`, `recoveryCode` or `assertion`): the session's method and time are renewed and the reply carries a fresh `accessToken` (same `sid`). Reauth needs a token with a session (400 otherwise); a challenge works once.

A host checks a token's claims with `mfa.Recent(claims, within, now, amr...)`: true when the session passed its second step (or a reauth) within `within`, with one of the `amr` values given (any when none).

## SAML: signed requests and single logout (`pkg/sso`)

Each workspace's SAML service provider has its own signing key (RSA-2048, a self-signed certificate, sealed with `IDENTITY_TOKEN_KEY`), made the first time an admin opens the connection. `GET /sso/connection` shows its certificate and fingerprint (`spCert`, `spFingerprint`) and the SLO URL (`spSloUrl`); the SP metadata publishes it (signing only: no encryption key, so encrypted assertions stay refused, D-15). `PUT /sso/connection {signRequests}` signs the AuthnRequests (a new connection follows the IdP's `WantAuthnRequestsSigned`). `POST /sso/connection/sp-key {action}` rotates it in two steps: `rotate` stages a next key, published beside the current one; `activate` makes it sign; `cancel` drops it.

Single logout uses the HTTP-Redirect binding, signed both ways, at `GET /sso/saml/:workspace/slo`. Signing out of a browser whose session came through SAML (`POST /logout {device:"yes"}`) answers `logoutUrl`, the IdP's logout address for the browser to go on to; the IdP's answer lands on `SSO_SIGNED_OUT_PATH` (default `/guard/login?signedout=sso`). A LogoutRequest from the IdP (signed by it, for this SLO URL, recent, seen once) ends the sessions it names, by NameID and SessionIndex, and their tokens at once. IdP-initiated sign-in stays refused (D-27).

## Host hooks (`pkg/org`)

- `SetAuthorizer(func(ctx, ws, userID, action) (bool, error))` answers identity's org-level checks: `org.members.manage` (seats, invitations, teams), `org.security.manage` (SSO connection, 2FA policy), `org.settings.manage` (workspace name and handle), `org.tokens.manage` (other people's keys), `org.roles.manage` (custom roles) and `org.audit.read` (activity). Without one, each is "an owner or admin", as before. The seat rules (nobody above their own seat, only an owner grants owner, one owner stays) apply whatever it answers.
- `OnSeatRemoved(func(ctx, tx, ws, userID, actorID) error)` runs inside the transaction that removes a seat, so a host can end what the seat gave (project memberships); an error keeps the seat.
- `SetSeatObserver(func(ctx, tx, SeatChange) error)` sees every seat change identity makes: `SetSeat` and `RemoveSeat` (`Via: "members"`, the owner or admin as actor) and a join through an accepted invitation (`Via: "invitation"`, whoever sent it as actor). `SeatChange` carries the workspace, actor, person, the seats `From` and `To` ("" for none) and, on a removal, the teams left. It runs inside the change's transaction, after `OnSeatRemoved`, so a host's audit row exists if and only if the change does; an error undoes the change. `SeatObserverHook()` (or `ObserveSeat`) lets a host record seat changes it makes itself (SCIM) the same way.

## Password rule (`pkg/secret`, `IDENTITY_PASSWORD_STRICT`)

A password is 7 to 128 characters wherever one is set: sign-up (`POST /secret`), the reset flow (`POST /reset-secret/update`), the signed-in change (`POST /secret/change`) and an initial password's change (`POST /secret/initial`). Outside it they answer **400** `secret_length`.

With `IDENTITY_PASSWORD_STRICT=true` the rule is 10 to 72 characters, and a password on the offline list of breached passwords (`pkg/secret/breached`, about 151,000 entries of 10 to 72 characters from SecLists' `Pwdb_top-1000000`, MIT; matched as typed and in lower case) is refused with **400** `secret_breached`. The list is embedded and read on the first check; `pkg/secret/breached/SOURCE.md` says how to refresh it. Passwords already set keep signing in; the rule applies the next time one is set. `secret.Lengths()` is the range in force, for a host's sign-up screens.

## Rate limits and lockouts (`IDENTITY_ABUSE_CONTROL`, `pkg/abuse`)

With `IDENTITY_ABUSE_CONTROL=true`, identity keeps counters and lockouts in Postgres (`IdentityRateCounters`, `IdentityLockouts`), so every instance sees the same counts:

- **Per address** (the client's, `ntxctx.RequestInfo`; set `TRUSTED_PROXIES` behind a proxy): `POST /login` 30 per 10 minutes, `POST /initiate` (sign-up) 10 an hour, `POST /otp` 20 an hour, `POST /otp/verify` 60 per 10 minutes, `POST /reset-secret/initiate` 20 an hour. `IDENTITY_IP_LIMIT_FACTOR` multiplies them (tests, or a host whose callers share an address).
- **Per sign-in name** (as typed, so an unknown name locks like a real one): from the fifth wrong password, `POST /login` locks the name for a minute, then twice as long after each further failure, up to an hour. A right password clears the count, a quiet day forgives it, and a password reset lifts the lock.

A refusal is **429** with `Retry-After` and the wait in words; the code is `rate_limited` or `locked`. Without the setting nothing is counted and nothing changes.

## Proof of work at sign-up (`IDENTITY_POW_REQUIRED`, `pkg/pow`)

A self-hosted stand-in for a captcha. `POST /pow/challenge` (open) answers `{challenge, bits, expiresAt, required, algorithm, rule}`: find any string `s` for which SHA-256(`challenge + ":" + s`) starts with `bits` zero bits (`IDENTITY_POW_BITS`, default 16, about 65,000 hashes, well under a second in a browser; at most 28). Challenges are signed with a key derived from `JWT_SECRET` and live 10 minutes.

With `IDENTITY_POW_REQUIRED=true`, `POST /initiate` (sign-up), `POST /otp` (a passwordless code) and `POST /username/login` need `powChallenge` and `powSolution` in the body: **400** `proof_of_work_required` without them, `proof_of_work` when they don't hold or were used already (`IdentityPowSpent` remembers each one until it expires). `pow.Solve` finds a solution in Go (tests, native clients). Without the setting nothing is asked. Challenges are limited to 30 in ten minutes from one address, except at the address of a workspace where people sign in with a username: a whole class asks for them at once there.

## Workspaces made by operators (`IDENTITY_SELF_SERVICE_WORKSPACES`)

By default everyone who signs up gets a workspace and can make more. With `IDENTITY_SELF_SERVICE_WORKSPACES=false` nobody does: sign-up makes only the account, `POST /my/workspaces` answers **403** `self_service_off`, `POST /workspace` is refused, and owners can't change their workspace's handle. The host makes workspaces itself: `account.CreateWorkspaceWithoutOwner` (safe to repeat with the same id), then `invitation.InviteFirstOwner`, which works only until the workspace has an owner. `org.AssignHandle` changes a handle on the host's authority.

## A sign-in address per workspace (`pkg/entry`)

For a host that gives each workspace its own address (`acme.example.com`). Off until the host calls `entry.Use(&entry.Rules{…})`; without it nothing below applies.

- `Rules.Site(ctx)` says which workspace's address a request came to (`Site{WorkspaceID, Origin, Home}`; the zero workspace is the host's own address, `Home` the address to sign in at when this one is an alias). `Rules.Origin(ctx, workspaceID)` is a workspace's address, and `Rules.SSOPath` the page there that finishes a single sign-on.
- **Single sign-on** starts at the workspace's address with that workspace's connection, whatever the email (`POST /sso/start {clientId, challenge, email?}`, `challenge` the base64url SHA-256 of a secret the page keeps). The provider's answer returns to that address with `?code=` or `?error=`, and `POST /sso/exchange {code, verifier}` works only there and with that secret (**401** `sso_other_browser`). At the host's own address `POST /sso/discover {email}` answers the workspace's `origin` instead.
- **What it proves.** A provider speaks for the domains its workspace holds (`sso.Directory.OwnsDomain`, asked again at each sign-in: `domain_unverified`), and only to its own workspace: the session's `bound` claim is that workspace, and switching to another is **403** `other_workspace`. Changing the account itself (password, email, second factors, keys, deletion) or accepting an invitation needs the person's own sign-in: **403** `own_sign_in_required`.
- **Required single sign-on** shuts the workspace, not the account: people of its domains still sign in with a password elsewhere, and opening that workspace is **403** `sso_required`. Sign-in answers list what is shut under `gated: [{workspaceId, name, reason}]`, and `GET /my/workspaces` gives each its `gate` and `origin`. An admin whose own address the rule covers must have signed in that way first (**409** `sso_try_first`), and again after a change to the issuer, client, secret or metadata: save it without `enforce`, sign in with it, then require it. The rule also locks the person's email address, whichever client their session names.
- `PUT /sso/connection` with `{"enforceOnly": true, "enforce": false}` stops requiring single sign-on and changes nothing else. It asks neither the provider nor the domains, so an admin who is still signed in can let people in while the provider is down.
- `sso.SetObserver` receives each change to a connection inside its transaction, and `sso.SetRecoveryRecord` names the DNS record that lifts an enforcement.

- **Phone sign-in** (`Rules.ProvenPhones`): `POST /otp` and `/otp/verify` with a phone number sign in only the account that proved the number (below). They make no accounts, an unknown number gets the same answers and no message, and a number has one budget of codes and tries whatever `clientId` is named, with the back-off of a password.

- **Required second factor** (`Rules.SecondFactor`): `PUT /mfa/policy {require, scope}` covers every member (`all`, the default) or the owners and admins (`admins`). Under the rule a workspace opens to someone it covers only from a session that has passed a second factor, however the session was made: **403** `second_factor_setup` for someone who has none, `second_factor_required` for someone who has one this session has not used (`POST /mfa/challenge`, then `/mfa/reauth`). Setting one up counts as passing it. Whoever turns the requirement on must have a factor. `mfa.SetPolicyObserver` receives each change inside its transaction. `mfa.Reset(ctx, tx, userID)` is for a host's own recovery process: it takes away someone's factors and recovery codes, and under the rule no workspace opens to them until they set up a new one. Call `revocation.EndAll(ctx, tx, userID, reason)` with it, to sign them out everywhere. Identity asks nobody anything before either: who may do it, and how the person is known, are the host's.

- **Handing a sign-in over** (`Rules.Handoff(ctx, workspaceID, origin)`, `Rules.HandoffPath`): for a workspace that also has an address the browser shares no session with, its own domain say (`Site.Home` set). People sign in at `Home` only: routes that take a password, a code or start a sign-in answer **403** `sign_in_elsewhere` (`details.origin`) at the other address. There the page calls `POST /handoff/start {clientId, challenge}` and goes to the `url` it gets, `Home`'s page with `?request=`; once signed in, that page calls `POST /handoff/approve {request}` and goes to its `url`, back at the other address with `#code=`; and that page calls `POST /handoff/exchange {code, verifier}` for a session. The code is good once, for a minute, at that address and with that browser's secret (**410** `handoff_gone`, **401** `handoff_other_browser`), and neither address is ever taken from a request. The session opens that workspace only and carries no platform role (root, global-admin), keeps the second factor and single sign-on it was made with, and ends when the first one does; signing out of it signs out of both.
- **One sign-in for all of a person's workspaces** (`Rules.Across`, `Rules.Own`, off by default; it needs `Rules.Handoff`, which must then also accept each workspace's own `Origin`, and refuse one that is suspended). Someone signed in at one workspace's address, or at the host's own (`Own`), goes on to another without signing in again, and no cookie is shared: the page at the address they want calls `POST /handoff/start {clientId, challenge, from}`, where `from` is the workspace they are signed in at or `"host"`, and goes to the `url` (`?request=&to=`); the page there calls `POST /handoff/approve {request, workspaceId}`, naming the workspace it showed the person (`to`), and goes back with `#code=`; `POST /handoff/exchange` as above. Ask the person before approving unless they have just chosen that workspace on your own page. What the workspace asks for still has to be met: a second step is asked for there, as after a password; one that requires single sign-on answers **403** `sso_required`; a session made by one workspace's identity provider opens no other (`other_workspace`). For those two, `details.url` is that workspace's page with `#link=<code>`: keep the code, let the person sign in there, and then call `POST /handoff/link {code, verifier}` with the new session, which makes the two sign-ins one (the code opens nothing, and lasts 30 minutes); someone who is not a member gets `not_a_member`. The new session is the person's own, lasts no longer than the first, and all sessions of one sign-in end together: signing out of any, or ending it under `/account/sessions` (which lists the sign-in once), signs out of every one. Going on to another workspace sends no new-sign-in notice.

Codes sent back with `?error=`: `invalid_request`, `expired`, `denied`, `misconfigured`, `provider_unreachable`, `provider_rejected`, `invalid_token`, `email_unverified`, `wrong_domain`, `domain_unverified`, `not_invited`, `suspended`, `error`.

## Invitations (`pkg/invitation`)

An invitation carries a seat and, optionally, roles: `POST /org/invitations {emails, role, roles: [{roleId, unitId}]}`, each over the whole workspace or one unit. Whoever sends it must be able to give each role then (`org.CheckAssign`, and the host's `Rules.MayGrant`) and still when it is accepted; a role that can no longer be given is skipped, the person joins without it, and the accept event lists it in `Skipped`.

`GET /org/invitations` answers the open ones. With `?ended=true` it also answers, as `ended`, the email invitations that expired unanswered in the last 30 days (`invitation.EndedFor`), so they can be sent again.

For a host:

- `SetURL(func(ctx, db, inv, token) string)` says where an invitation opens (a workspace's own address); "" keeps `PUBLIC_BASE_URL/invite/<token>`.
- `AllowSignUp(true)` lets someone with no account join from the emailed link with `POST /invitations/register {token, firstName, lastName, secret, confirmSecret, clientId, legal}`: the token went to that address only, so no code is asked. The account and the membership are made together or not at all. Off by default, and never for a shareable link. `GET /invitations/:token` says whether it applies (`signUp`) and whether the address has an account (`hasAccount`).

## Legal acceptances (`pkg/legal`, `IDENTITY_LEGAL_REQUIRED`)

`IdentityLegalAcceptances` records who accepted which document and version, when, by whom and where (`sign_up`, `sign_in`, or a host's own context). The catalog is the Terms of Service and Privacy Policy (accepted by a person) and the Acceptable Use Policy and Data Processing Addendum (accepted for a workspace); `legal.SetCatalog` replaces it with a host's own. A document's version is `IDENTITY_LEGAL_<ID>_VERSION` (use dates, which order as strings); `IDENTITY_LEGAL_<ID>_MATERIAL` names the oldest version an acceptance may be of and still count.

- `GET /legal` (open) lists the documents in force.
- `POST /secret` and a first `POST /otp/verify` take `legal: {terms: "<version>", privacy: "<version>"}` and record it. With `IDENTITY_LEGAL_REQUIRED=true` a sign-up without the current versions is **400** `terms_required` (checked before the code is spent).
- `GET /legal/status` is `{due: [...]}`: the person's documents they have no acceptance of that still counts (a material new version; an account made through a provider or SSO). `POST /legal/accept {documents: {id: version}}` records them (**409** `terms_changed` for a stale version; a workspace's documents are refused there).
- A host records a workspace's acceptance with `legal.Record(ctx, db, legal.SubjectWorkspace, workspaceID, doc, version, userID, where, now)` and reads it with `legal.AcceptedAt` or `legal.Due`.

## Closing and erasing an account (`pkg/deletion`, `IDENTITY_DELETION_GRACE_DAYS`)

`POST /account/close` (and `DELETE /account`) with `{confirm: "<email>"}` closes the caller's account as before: sign-in refused, devices and refresh tokens dropped, every issued token revoked. It also sets `IdentityUsers.purge_at` and answers it as `purgeAt`:

- **Grace:** with `IDENTITY_DELETION_GRACE_DAYS=N`, `purgeAt` is N days on and a notice goes out (template `account-deletion`, data `date`, `link`). Signing in before then (password, passwordless, SSO, or the second step of any of them) reopens the account. Without it, the account is closed for good at once, as before.
- **Erasure:** nothing is erased until the host runs `deletion.Purge(ctx, db, now, limit)` on a timer. For each closed account whose `purge_at` has come it calls the host's `SetPurgeElsewhere` hook (an error leaves the account for the next run), then `deletion.Erase`: identity's rows for the person are deleted, workspaces no one else is in are deleted, and the account row stays as an empty id (`email` becomes `deleted:<id>`, so the address can sign up again). Legal acceptances, revocations, the org audit trail and invitations sent are kept. `deletion.PersonTables()` lists both, and a test holds every `user_id` table to it.
- **Host hooks:** `SetSoleOwner(func(ctx, userID) ([]string, error))` names the workspaces only this person owns: closing answers **409** `sole_owner` until they hand them over. `SetOnRequested` runs at once on closing (stop what the person's apps are doing).

## Data export (`pkg/export`)

`POST /account/export` answers `{url, token, expiresAt}`: a download link that works once, for 24 hours. A person with a second factor proves it first, as for changing their factors (`challenge` from `POST /mfa/challenge`, and `code`, `recoveryCode` or `assertion`). The person is told by email (template `data-export`, data `until`, `link`; the download link itself is never sent), and `IdentityExports` records who asked and downloaded, when and from where (`GET /account/exports` is the history).

`GET /account/export/download?token=…` needs no session (the link is the credential): the host's builder (`export.SetBuilder(func(ctx, userID, w io.Writer) error)`) writes the archive, a zip of every part's data, straight into the response; nothing is stored. A used, expired or unknown link, or one of a closed account, is **410** `export_gone`. Without a builder both routes answer 503. The link is `PUBLIC_BASE_URL` + `IDENTITY_PUBLIC_PATH` (default `/api/apps/identity`) + `/account/export/download`; the file is `IDENTITY_EXPORT_NAME` (default `export`) and the date.

## Open routes (`app.OpenRoutes`)

A host whose gateway refuses unauthenticated requests by default lets through the routes in `app.OpenRoutes` (prefix, methods, and the reason each must be open), as mounted under `/apps/identity`: sign-in, sign-up, passwordless and reset codes, the second sign-in step, refresh and sign-out, the device-cookie session, the apps' OAuth handshake, provider sign-in, SSO (OIDC callback, SAML metadata, ACS and SLO, DNS recovery), an invitation's details, `GET /legal` and the data export link. Every route that needs a session still checks it itself. notification has its own (`/apps/notification/capture`).

## Refresh-token rotation (`IDENTITY_REFRESH_ROTATION`)

By default `POST /refresh` issues an access token and the refresh token stays the credential for its 30 days. With `IDENTITY_REFRESH_ROTATION=true` each refresh token works once: the answer carries a new `refreshToken` of the same sign-in (same absolute end), and a spent token presented again revokes every token of that sign-in, the newest included (someone else may hold a copy). A refresh token unused for `IDENTITY_REFRESH_IDLE_DAYS` (default 14) is refused. Every refusal is the same 401. A native client that turns this on must store the new token each time.

## New-sign-in notice (`IDENTITY_NEW_DEVICE_NOTICE`)

With `IDENTITY_NEW_DEVICE_NOTICE=true`, identity remembers the devices each person signs in from (`IdentityKnownDevices`), and the first sign-in from one they never used, when they have used another, sends a notice (template `new-sign-in`, data `device` such as "Chrome on macOS", `when`, `ip`, `link`) by email, or by SMS for an account with only a phone.

## Units and roles over them

A team is also a unit of the organisation. A role can be given over the whole workspace, or over one
unit and everything beneath it (`unitId` on `POST /org/roles/:id/assignments`). What is held over a
unit is never in a token: read it with `org.Service.UnitGrants` and `Below`. A host can set its own
unit kinds, make names unique beneath a parent instead of in the workspace, refuse a deletion and
limit who grants what (`org.SetRules`), keep built-in roles (`SeedRole`), and record each change in
its transaction (`org.SetChangeObserver`). Without these, identity behaves as it always has.
