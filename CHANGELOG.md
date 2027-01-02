# Changelog

All notable changes to gox-apps are documented here.
Format follows [Keep a Changelog](https://keepachangelog.com/en/1.0.0/).

---

## capital — one-off payments to merchants, and a workspace's own codes (not released yet)

Off until a host uses it; nothing changes for hosts that don't. One migration, `AddCapitalVoucherCodes`, adds columns to the two voucher tables.

- **Provider by currency:** `PAYMENTS_ROUTES` (`NGN:paystack,*:stripe` by default) and `providers.MerchantsFromEnv()`, for one-off payments. Card checks and budgets keep their own providers.
- **`payment.Merchant`** (Paystack, Stripe, a stand-in): payments the server opens and asks about (`OpenPurchase`, `ReadPurchase`, `PaidFor`), with the product's tag checked strictly, and no webhook needed.
- **Straight to a merchant's account:** Paystack subaccounts with a flat split, and Stripe Express accounts with direct charges and an application fee. `payment.MerchantAccounts` makes them and asks the provider whether they are ready.
- **Time limits:** `SetTimeout` on the Paystack and Stripe providers ends a call that gets no answer. Providers from `MerchantsFromEnv` have 25 seconds; the others none, as before.
- **Refunds** in full or in part, also of split payments, each under the host's own reference and made once.
- **Package `voucher`:** codes of a workspace's own, percent or fixed, for some items, with limits that hold under many buyers at once, and for an order that is paid after it gave its use up (`Take`). The voucher routes leave them out.

## audit v0.0.16 — clearing a big log in batches

- **`record.PurgeBatch(db, cutoff, limit)`** deletes at most `limit` old entries, the oldest first, each batch in its own transaction, for a retention job over a log too big to clear in one statement. `Purge` is unchanged.

## identity v0.0.39 — a workspace's own sign-in; usernames and PINs; stricter single sign-on

**What changes for every host** (the rest is off until a host turns it on):

- **Required single sign-on:** it can be required only after a sign-in that worked with the settings being saved, not with older ones, and it is asked again when those settings change. Nobody leaves the rule by changing their address from another client's session. While the provider is down, `PUT /sso/connection` with `enforceOnly` stops requiring it.
- **Owners:** two owners cannot remove each other at the same moment and leave a workspace without one.
- **Invitations:** joining from one signs a new person in even when the workspace asks for a second factor first, and says so (`gated`).
- **Closing an account** that has only a phone number asks for that number.
- **Migrations:** new tables for hand-overs, second-factor resets, phones and usernames; roles over a unit; an address is unique only where there is one. They run by themselves.

New, by host choice:

- **Sign-in per workspace (`pkg/entry`):** each workspace can have its own sign-in address; required single sign-on shuts the workspace and not the account; a sign-in can be handed over to a workspace's own domain (`/handoff`); one sign-in for all of a person's workspaces (`Rules.Across`), where signing out ends all of it.
- **Usernames and PINs (`pkg/username`):** for people with no email address, given out by their workspace.
- **Phones (`pkg/phone`):** numbers people have proven, and codes by SMS that sign in only those (`Rules.ProvenPhones`).
- **Second factor:** required of a workspace's admins only; security keys across a host's addresses (`mfa.SetKeys`); a host's own recovery (`mfa.Reset`).
- **Organisation:** roles over a unit and everything beneath it, host-defined unit kinds and built-in roles (`org.SetRules`); invitations that carry roles; `org.SetReader`, `org.AddMemberInTx`, `org.PurgeActivity`, `invitation.CheckRoom`.
- **Provisioning:** `IDENTITY_SELF_SERVICE_WORKSPACES=false` stops sign-up and members making workspaces (default unchanged); `CreateWorkspaceWithoutOwner`, `InviteFirstOwner`, `AssignHandle`.

Needs core v0.0.35: a session limited to one workspace never administers the platform.

## notification v0.2.0 — an SMS is taken, refused or unknown

- **Outcomes:** providers say whether an SMS was taken, refused, or may have gone out (`ErrOutcomeUnknown`). `SMSMessage.Once` stops failover on an unknown outcome, so that the message is not sent twice; without it failover goes on as before.
- **Hosts with their own queue:** `SendSMS`, and a gate asked before each SMS.
- **Text (`pkg/sms`):** the size of a message in parts, and `Fold` to plain GSM-7 letters that keeps the marks of other scripts.
- **Termii:** `TERMII_CHANNEL` chooses the route (default `generic`, as before); numbers are sent without a plus.

## figs v0.0.12 — tables from files

- **`pkg/table`:** reads uploaded CSV and Excel files within limits of size, time and memory, and writes CSV that no spreadsheet runs as a formula.
- File resources are marked platform-wide, so a host can turn on the CRUD tenant guard. Built outside the workspace, figs now asks for the core version that has this.

## assets v0.0.10 — a tenant guard can be on

- File resources are marked platform-wide, so a host can turn on the CRUD tenant guard. Built outside the workspace, assets now asks for the core version that has this.

---

## capital v0.2.0 — one Stripe customer per workspace

- **Card checks on the workspace's customer:** `payment.CustomerCardChecker` adds `InitCheckFor(customer, …)` to a `CardChecker`. Stripe opens the setup-mode check on the customer the host passes; with `""`, or a customer Stripe answers `resource_missing` for, it creates a customer for the workspace (metadata `workspaceId`) instead of finding one by billing email. The answer carries `"customer"`. Before, two workspaces with one billing email shared one Stripe customer and its saved cards. `InitCheck` is unchanged.
- **Fakes:** `Fake` implements `InitCheckFor`; its Verify returns the check's customer.

---

## capital v0.1.0 — declines apart from no answer; card checks without a charge; idempotent charges; webhook helpers; fakes

**Breaking** for hosts that read a nil error from Stripe's or Paystack's Verify or Charge as "the provider answered". Hosts that only look at `Status` keep working, but must now handle an error too.

- **Errors:** a decline or refused request is `Status: false` with a nil error, the provider's reason in `Message` and its code in the new `ProviderResponse.Code` (before: always "Provider charge request failed"). No answer, 5xx, 429, 409, 401/403 and Stripe's `idempotency_error` are a `*payment.ProviderError` (before: `Status: false`, nil error). A charge returning one may have happened: retry with the same reference. `PaymentService`'s charge leg stops trying the owner's other cards after one.
- **Idempotency:** Stripe's Charge sends `Idempotency-Key: <reference>:<card>`; Paystack's Charge reads the transaction of a reference Paystack calls a duplicate and answers with its outcome.
- **Card checks:** `payment.CardChecker` (`InitCheck`, `VerifyCheck`) and `payment.Refunder` (`Refund`). Stripe uses Checkout in setup mode (nothing charged); its Verify reads setup-mode sessions through their SetupIntent. Paystack charges and refunds (`POST /refund`).
- **Webhooks:** `providers.VerifyStripeSignature`, `VerifyPaystackSignature`, `SignStripe`, `SignPaystack`.
- **Fakes:** `providers.NewFake(name)`.
- **Configuration:** `STR_BASE_URL` (default `https://api.stripe.com`).
- `NewWalletServiceForTest` optionally takes the transactions entity.

---

## identity v0.0.27 — keys belong to their holder; strict RBAC; account changes; host hooks

Security fixes (Origine S6 I-2, I-3). **Breaking** for consoles that let every member manage the workspace's keys or let workspace owners edit RBAC.

- **API keys:** `GET /keys` lists the caller's own keys; owners and admins (`org.tokens.manage`) see the workspace's. `DELETE /keys/:id` revokes one's own key, or, for owners and admins, anyone's; `POST /keys/:id/rotate` is the holder's only (403 for an admin, 404 for anyone else). Before, any member, guests included, listed, revoked and rotated every key in the workspace, and a rotation handed the caller a new secret for someone else's key. `/keys` now works only on keys of its own brand (`IDENTITY_KEY_BRAND`): keys a host issues under another brand are not listed or changed there. New `apikey.Service.ListIn` and `HolderIn`.
- **RBAC strict by default:** role, role-type, permission and permission-type writes need a platform admin unless `IDENTITY_RBAC_STRICT=false`. Before, workspace owners and admins wrote the global tables unless it was set.
- **clientId:** `/login`, `/initiate`, `/otp` and `/otp/verify` refuse a missing `clientId` (400); `POST /my/workspaces` refuses a session that names no client.
- **Owner switch:** `POST /switch` lets an owner into their workspace from any client, recording the owner membership for that client. Members still need a membership under their client; deleted workspaces stay closed.
- **Account:** `PATCH /account {name}`; `POST /account/email` and `/account/email/verify` (a code to the new address, a notice to the old: templates `email-change`, `email-changed`). The time zone is no longer set-once.
- **Host hooks (`pkg/org`):** `SetAuthorizer` answers the org-level checks (members, teams, invitations, SSO, 2FA policy, workspace name and handle, keys, custom roles, activity); without it behaviour is unchanged. `OnSeatRemoved` runs in the seat removal's transaction; `RemoveSeat` is now one transaction and its audit entry counts the teams left.

## identity v0.0.26 — other people's accounts are a platform admin's

Security fix (PLAN U26, the same hole Yan's fork closed). **Breaking** for any console that let workspace owners use the generic resources.

- The generic resources over many people's rows — `user`, `token`, `device`, `device-log`, `device-session`, `attribute`, `client`, `client-log`, `invite`, `provider` (its list too), `provider-log`, `user-client-workspace`, `workspace` — and `POST /token/user` need a platform admin (`ROOT_USER_ID`, or a `root` / `global-admin` role). Before, any signed-in person could read, edit or delete another account by id (`PATCH /user/:id` changed its `ref`, `status` or stored a raw `secret`), make themselves owner of anyone's workspace (`POST /user-client-workspace`) and mint tokens for anyone; anyone could list provider rows. A person's own records stay on the account routes.
- Tests: Postgres pools are capped and idle connections expire, so the suite no longer runs a shared Postgres out of clients.

**Check your data:** `IdentityUserClientWorkspaces` rows that make someone an owner of a workspace they did not create, and users whose `ref` or `status` changed unexpectedly.

## Scaffold apps mounted with no middleware decide who may call them (PLAN U26)

Security fix. **Breaking** for anyone who relied on the open routes. Needs core with `coreauth.Caller`, `Admin`, `Internal`, `SecureCaller`, `SecureAdmin` and `AdminWrites`. Every product mounts these apps with `router.Mount("apps/<name>", ...)` and no middleware, so each route now carries its own guard: **public**, **Caller** (a session, acting only on the caller's own data), **Admin** (`ROOT_USER_ID` or a `root` / `global-admin` role; a workspace owner is not one), or **Internal** (a call signed by `core/http.Client.Internal` with `HMAC_KEY`, or an admin's session). Services that call the Internal hooks over HTTP must sign with `Client.Internal`.

- **polylog v0.0.10:** every resource, `config`, `root-source`, `root-sink` and both dashboards (platform-wide counts, open to anyone) need an admin. The webhook routes (`ingest/:id`, `ingest/source/:id`, `ingest/channel/:id`) stay public but take deliveries for a registered source or channel only (404 otherwise; they stored anything posted under any id), and a channel's delivery is held to its source's signature rule; `POST /ingest` and `/ingest/batch` stay open for browser SDKs but refuse any item for a source with a signature rule. Dashboards and ingest are documented with typed responses. Hosts whose web client registers `root-source` on every signed-in load (scaffold ngx-common before 2673ed2) now get 403 there.
- **cron v0.0.11, queue v0.0.10, controller v0.0.10, health v0.0.10:** register, pop, push, log, ping and the routes other services call are Internal (anyone could register cron jobs, read other apps' queue payloads, or make the health app poll a URL of their choosing); their resources are admin only. `GET /` and `controller/now` stay public.
- **cache v0.0.9:** every route is admin only (it holds codes and session data).
- **flags v0.0.10:** `register`, `log`, `status`, `limit` are Internal; `environment`, `environment-type`, `flag`, `flag-log` admin only.
- **figs v0.0.11, statics v0.0.10, assets v0.0.9:** writes need an admin; statics lists stay readable by anyone, assets files by a signed-in caller.
- **audit v0.0.14:** `log` is readable within the caller's own workspace and written by an admin; `activities` takes the workspace from the session (mounted bare it always saw none).
- **blobs v0.0.9:** uploads and downloads need a session and stay in the caller's workspace; a missing file is a 404, never the storage error. `file` is workspace-scoped; `page` readable through the caller's files only.
- **fuss v0.0.10:** search, recent and lookup need a session and see only the caller's workspace (search matched every tenant's index); `history` is the caller's own, `token` the workspace's, `token-log` admin only.
- **forms v0.0.9:** forms, fields and submissions belong to their workspace; `one/:id` stays public on purpose (render a shared form, store a submission).
- **notification v0.0.14:** `scope` and `priority` need a session; a subscription is readable and changeable only by the address's owner; `rule` and `template` are admin only; `log` the recipient's own; `message` takes the caller's context so `ScopeToOwner` works, and is an admin's only while a host has not called it. A caller with no workspace sees only the inbox messages that belong to none (it saw every workspace's). A read publishes `apps.notification.inbox.read`. Inbox responses are typed (`Page[InboxItem]`).

## capital v0.0.10 — every route says who may call it

Security fix (PLAN U26). **Breaking** for anyone who relied on the open routes; needs core with `coreauth.Caller/Admin/Internal/AdminWrites`.

- The app routes that act on a plan, payment or card (`debt`, `accrual`, `status`, `user-plan`, `init`, `default-provider`, `pay`, `verify/:type`, `:type/reference/:reference`, `:type/charge/:providerId`, `user-plan/compute-upgrade`), the wallet (`wallet/*`) and `voucher/list` / `voucher/verify/:token` need a session and act on the verified caller only. Before, all answered anonymous callers. `GET /` and `GET /providers` stay public.
- `usage/start|update|stop` and `plan/change|subscribe` name the user in the body, so they now need a call signed by `core/http.Client.Internal` (`HMAC_KEY`) or a platform admin.
- `account`, `payment`, `plan`, `usage`, `voucher` (the caller's workspace) and `transaction` (the caller's own) are readable by a signed-in caller and writable only by a platform admin; `rate` and `plan-type` likewise, unscoped. `payment-log` and `voucher-type` (it holds redeem tokens) are platform-admin only. Before, any signed-in caller could read and write every tenant's rows.
- Saved cards (`provider`) are scoped to accounts in the caller's workspace; the owner may change only `primary`, and only an admin creates one by hand.
- `verify/:type` completes only a payment of the caller's own plan: by reference alone it linked another person's card to the caller's account. `pay` / `charge` with a `providerId` use only a card on the plan owner's own account.
- The flags app is imported for its services only: its `flag` CRUD was served, unguarded, as `/apps/capital/flag`. That path is gone.
- The bus handlers (off unless a host registers `Subscriptions`) are fixed: `apps.capital.payment.debt` saved the owed total as one more unpaid row, so every debt run doubled the debt (it records nothing now); `payment.pay` no longer records again a payment PaymentService has saved; usage events from `UsageService` were ignored (no `rateId`) and are recorded; heartbeat accruals happen once per period; sign-up's two wallet events make one account.

## common v0.0.10 — tag and project links stay in the caller's workspace

Security fix (PLAN U26). **Breaking** for anyone who relied on the open routes.

- `tag-type` and `project-type` `sync`, `attach` and `detach` need a session (before, anonymous callers could link and unlink tags and projects on any entity) and work only inside the caller's own user, client and workspace: new links take them from the session, sync reads only the caller's links, an id resolves only to the caller's own type, and a caller with no workspace gets 403.
- `project`, `project-type`, `tag` and `tag-type` are scoped to the caller's workspace (list, read, write). `rate` is readable by a signed-in caller and writable by a platform admin; `ip` and `rate-log` are platform-admin only. `currency/:currency` and `location` stay public.

## identity v0.0.17 — sign out one session with its refresh token

Additive. `POST apps/identity/logout` accepts `{"refreshToken": "..."}` and ends that one session by deleting its record, so a native app can sign out of one phone without signing out the others or leaving the token usable. The token must verify; signing out twice is a 200. Without `refreshToken` the route behaves as before.

## identity v0.0.16 — `POST /refresh` for native apps

Additive; nothing existing changes.

Sign-in has always returned a refresh token, but no route accepted it, so a native app could not stay signed in once the access token expired. `POST apps/identity/refresh` with `{"token": "<refreshToken>"}` returns `{accessToken, user}`.

- Refused with one 401, whatever the reason: not a refresh token on record (signed out), expired, issued before a "sign out everywhere", account closed or suspended, or a workspace the person has left.
- Claims are rebuilt from the database, so a role removed since sign-in is not carried into the new token.
- Issues an access token only and writes nothing; the refresh token is not rotated.
- The browser shell is unaffected: it keeps re-minting through its device cookie (`GET /sessions`).

## identity v0.0.15 — RBAC writes are authorised

Use v0.0.15: v0.0.14 carries the same fix but does not build outside the workspace.

Security fix. Anyone could grant themselves any role: `POST /role/attach`, `detach`, `sync` and the `permission` equivalents needed no session, and `ResolveRoles` ignored the user, so a role attached to one person reached their whole workspace.

- `role` and `permission` link routes need a session.
- Writes to `role`, `role-type`, `permission` and `permission-type` need a platform admin (`ROOT_USER_ID`, or a `root` / `global-admin` role) or the owner or admin of the token's workspace. Ordinary members get 403.
- A workspace admin's role links stay in their own client and workspace, and can't touch `root`, `global-admin` or `global-member`.
- A role attached to a user now applies to that user only. Rows with no user entity still apply to everyone in scope.
- Tokens add the name of each attached role type to `roles`, beside the existing id.

**Opt-in:** `IDENTITY_RBAC_STRICT=true` makes every RBAC write platform-admin only. Role types and permissions are global tables, so by default a workspace owner can still change them for every tenant; the console's Roles and Permissions screens depend on that. Self-serve products should turn this on.

**Check your data:** any `IdentityRoles` row you can't account for, especially one naming `global-admin`, may have been created through the open routes.

## [Unreleased]

### Added

- **audit** — `pkg/batch/SummaryBatch`: hourly background aggregation of audit log metrics, triggered by the `apps.cron.heartbeat.hourly` event subscription
- **common** — `GetLocation` now calls [ip-api.com](http://ip-api.com) for real geo-IP resolution (country + city) and falls back to storing `US` when the lookup fails; configurable via `GEO_API_URL`
- **capital** — `wallet` resource: `POST /wallet/init`, `GET /wallet/detail`, `GET /wallet/balance`, `POST /wallet/upgrade`, `GET /wallet/transactions`
- **figs** — `/file` CRUD REST resource exposed via router
- **figs** — Real Excel converter using `xuri/excelize/v2`
- **figs** — Real PDF converter using `go-pdf/fpdf`
- **figs** — JSON Schema validation using `xeipuuv/gojsonschema`
- **figs** — YAML Schema validation (parses YAML, validates against JSON Schema)
- **figs** — S3-compatible object store using `aws-sdk-go-v2`
- **health** — `pkg/task/SummaryTask`: 10-minute background health summary computation
- **identity** — Full `AuthService` with Bearer, Basic, API Token, and HMAC auth methods; role and permission resolution embedded in JWT claims
- **notification** — `pkg/provider/ProviderService`: Mustache template rendering, Mailgun email, Zoho Mail email, web (Message record) delivery
- **polylog** — `pkg/pipeline/PipelineService`: `POST /ingest` endpoint, async event processing, `WebhookSink` dispatch

### Changed

- **blobs** (gox-packages) — `S3Provider` is now fully implemented using `aws-sdk-go-v2`; `BlobsConfig` gains `S3AccessKey` / `S3SecretKey` fields

### Added (gox-packages)

- **core** — `image` package: SVG generator with solid, gradient, and pixel variants

---

## Previous

See [VERIFY.md](VERIFY.md) for the full feature-parity audit between gox-apps and ntx-apps.
