# capital

Go/Goose microservice for payments, accounts, wallets, and financial transactions.

## Overview

`capital` is the financial core. It manages accounts (wallets), payments, vouchers, subscription plans, rates, and usage records. The wallet resource provides a user-facing interface to account balances and transaction history.

## Endpoints

### Core CRUD

| Method | Path | Description |
|--------|------|-------------|
| GET/POST/PATCH/DELETE | `/accounts` | Account CRUD |
| GET/POST/PATCH/DELETE | `/payments` | Payment CRUD |
| GET/POST/PATCH/DELETE | `/paymentlogs` | PaymentLog CRUD |
| GET/POST/PATCH/DELETE | `/plans` | Plan CRUD |
| GET/POST/PATCH/DELETE | `/plantypes` | PlanType CRUD |
| GET/POST/PATCH/DELETE | `/providers` | Provider CRUD |
| GET/POST/PATCH/DELETE | `/rates` | Rate CRUD |
| GET/POST/PATCH/DELETE | `/transactions` | Transaction CRUD |
| GET/POST/PATCH/DELETE | `/usages` | Usage CRUD |
| GET/POST/PATCH/DELETE | `/vouchers` | Voucher CRUD |
| GET/POST/PATCH/DELETE | `/vouchertypes` | VoucherType CRUD |

### Wallet

| Method | Path | Description |
|--------|------|-------------|
| POST | `/wallet/init` | Find-or-create the current user's account |
| GET | `/wallet/detail` | Fetch account details |
| GET | `/wallet/balance` | Return bookBalance + availableBalance |
| POST | `/wallet/upgrade` | Update daily/monthly limits |
| GET | `/wallet/transactions` | Paginated transaction list |

## Entities

Account, Payment, PaymentLog, Plan, PlanType, Provider, Rate, Transaction, Usage, Voucher, VoucherType

## Module

```go
import "github.com/thescaffold/gox-apps/libs/capital/app"

app.AppModule{}
```

## Payment providers

`app/provider/providers` implements `payment.Provider` (Init, Verify, Charge) against Stripe, Paystack and Flutterwave. A host registers them on `PaymentService` with `providers.Register(svc)`, or calls them directly. Each reads its settings from the environment:

| Variable | Provider | Meaning |
|----------|----------|---------|
| `STR_SECRET_KEY` | Stripe | the secret key (sk_…) |
| `STR_BASE_URL` | Stripe | the API, default `https://api.stripe.com` (tests point it at a stand-in) |
| `PSK_SECRET_KEY` | Paystack | the secret key; it also signs Paystack's webhooks |
| `PSK_BASE_URL` | Paystack | the API, default `https://api.paystack.co` |
| `PAYMENTS_ROUTES` | `providers.MerchantsFromEnv` | the provider of one-off payments by currency, default `NGN:paystack,*:stripe` |
| `FLW_SECRET_KEY`, `FLW_BASE_URL` | Flutterwave | the secret key and API |

**What an answer means** (Stripe and Paystack; see `app/payment/payment.provider.go`):

- `Status: true`, nil error: verified, paid or refunded.
- `Status: false`, nil error: the provider answered and took nothing. A decline carries the provider's reason in `Message` and its code in `Code` (Stripe's `decline_code` or `code`; `declined`, `invalid_request`; `pending` for a charge accepted but not settled, which its webhook confirms later).
- An error (`*payment.ProviderError`: `StatusCode`, `Code`, `Message`, `Temporary()`): no answer settled it (network, 5xx, 429, 409, a refused key). A charge may have happened: retry with the same reference, not a new one. Stripe's charges carry an `Idempotency-Key` (the reference and the card), and Paystack refuses a reference twice (Charge then reports what became of the first attempt), so a retry charges once.

Flutterwave still answers every failure as `Status: false` with a nil error.

**Card checks** (`payment.CardChecker`): save a card for later charges and keep no money. `InitCheck` opens one and says how under `"check"`: `setup` (Stripe Checkout in setup mode, nothing charged) or `refund` (Paystack, which saves a card only with a charge: the browser charges the host's amount and `VerifyCheck` refunds it). `VerifyCheck` answers as `Verify`, with the saved card in `Data`. If a Paystack refund fails the card is still saved, with `Code: "refund_failed"`; call `Refund` (`payment.Refunder`) again.

**One customer per workspace** (`payment.CustomerCardChecker`, Stripe and the Fake): `InitCheck` finds the Stripe customer by billing email, so two workspaces with one email share a customer and its cards. `InitCheckFor(customer, …)` takes the customer id the host keeps for the workspace; with `""` (or a customer Stripe no longer has) it creates one for the workspace and never looks one up by email. The answer's `"customer"` names it: store it and pass it to the next check.

**Which product a payment is for.** Several products may share one account at a provider, so a payment says whose it is, by the client name the host gives (`SetCardProviders("envelope", …)`, `collect.New(…, "envelope", …)`, `wallet.New(…, "envelope", …)`):
- **Custom data:** `product` in Stripe's `metadata` and Paystack's `metadata` (also under `custom_fields`, which Paystack's dashboard shows).
- **Reference:** `<product>-<kind>-<id>`, with kind `bud` (a budget charge; also `-<try>`), `chk` (a card check) or `pay` (a payment the browser makes). Paystack's transaction list can't be filtered by custom data, so this is how to find a product's payments there. A client that isn't a name (an id) keeps the old references.
- **Checked:** a Paystack payment tagged for another product saves no card, and is held for staff instead of credited to a wallet.
- **Opened by the server** (`payment.Opener`, Paystack): with `"resume": true` in `POST /budget/card/start` or `/budget/wallet/fund`, the answer has an `accessCode` for Paystack's popup (`resumeTransaction`), and the amount and tag are the server's. Without it the browser opens the payment under the reference, as before, and it carries no custom data.

**No webhook is needed.** Every outcome is read from the provider: the collector reads unsettled charges, the wallet's `Sweep` reads payments nobody confirmed (every half hour at most on their first day), and `budgets.RetryRefunds` finds card checks that were paid and never confirmed. A host may still use webhooks to ask sooner.

**Webhooks:** `providers.VerifyStripeSignature(header, body, secret, tolerance)` (the `Stripe-Signature` header, the endpoint's whsec_ secret) and `providers.VerifyPaystackSignature(header, body, secret)` (`X-Paystack-Signature`, the secret key) check a webhook's raw body. `SignStripe` and `SignPaystack` make the headers for tests.

**Fakes:** `providers.NewFake(name)` is an in-memory provider for development and tests: no keys, nothing charged. A card email containing `+decline` is declined; `+unreachable` gives a `ProviderError`.

**One-off payments, for the host or for a merchant it serves** (`payment.Merchant`, `payment.MerchantAccounts`; Paystack, Stripe and a stand-in). For a host that sells something, or whose customers do (a marketplace, schools, shops). Nothing of it runs unless a host calls it.
- **Provider by currency:** `providers.MerchantsFromEnv()` reads `PAYMENTS_ROUTES` (`NGN:paystack,*:stripe` by default) and the keys above; `merchants.For("NGN")` is the provider. `PAYMENTS_FAKE=1` gives stand-ins. Card checks and budgets do not read the routes.
- **Opened by the server:** `OpenPurchase` fixes the amount, the tag and the split, and answers an access code for Paystack's popup or a client secret for Stripe.js. Write the payment down with its reference first: a lost answer is then found again.
- **Asked, not told:** `ReadPurchase` says what was paid, and `Purchased.PaidFor(purchase)` whether that settles it: paid, in full, in its currency, under its reference, to its account, and with the product's own tag. In an account several products share, a payment with another tag, or none, is never taken for yours.
- **Straight to the merchant:** with `Purchase.Account` the money goes to a Paystack subaccount (flat split: `Fee` is what the host keeps, and the subaccount bears Paystack's fee) or to a connected Stripe Express account (a direct charge: `Fee` is the application fee). The browser then needs `Stripe(publicKey, {stripeAccount: account})`.
- **Time limits:** a call of a provider from `MerchantsFromEnv` ends after 25 seconds, as no answer. `SetTimeout` sets another, also for a provider made with `NewPaystack` or `NewStripe`, which have none by themselves.
- **Accounts:** `CreateAccount`, `UpdateAccount` and `ReadAccount` (whose `Ready` is asked from the provider: sell nothing to an account that isn't), `AccountLink` for Stripe's own onboarding pages, `Banks` and `ResolveBank` for Paystack.
- **Refunds:** `RefundPurchase`, in full or in part, under a reference of your own, so that one whose answer was lost is not made twice. Paystack has no idempotency key for refunds: when `RefundPurchase` had no answer, ask `ReadRefund` for a while before calling it again. It is `done` only when the provider says so (`ReadRefund`). `ReturnFee` gives the merchant the host's fee back in proportion (Stripe).

**A workspace's own codes** (package `voucher`, over the voucher tables): percent or fixed, for some items, between two days, at most so many uses in all and for each buyer. `Hold` keeps a use in the transaction of the buyer's order with the code's row locked, so limits hold under many buyers at once; `Take` (within the limits, also when the money comes late), `Spend` (whatever the limits) and `Release` end it. The voucher routes do not show or take these codes.

## Budgets (`budget/`)

The pricing and billing engine shared by Origine, Envelope and Octopus. The design is in Origine's `index/v3/drafts/BUDGETS.md`; the decisions are Origine D-327–D-332. The package holds the rules only, with no database and no HTTP, and returns `Event`s for the host to store and act on.

- **`Catalog`:** a product's priced `Item`s, its `Band` ladders and its trial caps. Each item has a `Kind` (hourly, counted, GB-month, seat-day, flat monthly, licence) and a `Halt` (block new, pause, keep).
  - Cost, fee and margin are internal (`json:"-"`).
  - `Validate` refuses a price below break-even unless the item is marked `AllowLoss`.
  - `PriceFor(cost, feeBP, marginBP)` is the formula: loaded cost ÷ (1 − fee − margin).
- **`Account`:** one workspace's budget for one calendar month, for the band or an add-on (the Envelope Assistant).
  - Usage draws it down through `Reserve` (seats, packs, storage on hand), `Record` (counted usage) and `Start`/`Stop`/`Accrue` (hourly items).
  - `Check` refuses, or warns with the hours left and the band that covers it.
  - It sends 90% and 100% alerts and a forecast alert.
  - At 100%, a halt absorbs up to 2% of late-counted usage; continue charges overage in steps of 25% of the band, up to 2× the band.
  - A trial's budget is capped, and so are its groups of items.
  - `Upgrade` takes effect now; `Close` totals the month; `Renew` opens the next one.
- **`Subscription`:** a workspace's lifecycle.
  - A 14-day trial without a card, with reminders 3 days and 1 day before its end.
  - No card at the end: a halt, then deletion 14 days later.
  - A failed renewal charge: 7 days of grace, a halt, then deletion 7 days later.
  - Notices 3 days and 1 day before deletion; `AddCard` and `Paid` resume.
- **Money and quantities** are int64 micro-units (`Micro`, `Dollars`, `Units`), so sub-cent prices and fractional hours stay exact.

**`budget/engine`** keeps all of this in Postgres (`migrations.CreateCapitalBudgets`):
- **Tables:** one subscription per workspace and product; one account per budget and month; an append-only ledger with idempotency keys; closed months; and events.
- **Locking:** every change locks the workspace's subscription row, so concurrent usage adds up exactly.
- **Operations:**
  - `Subscribe` (hidden bands only with `AllowHidden`);
  - `Record`, `Reserve`, `Release`, `Start`, `Stop`, `Check`;
  - `AddCard` (a trial converts and is charged the rest of the month);
  - `Upgrade` now, `Downgrade` at renewal, `SetPolicy`;
  - `AddonOn` and `AddonOff` (needs a card);
  - `RenewalFailed`, `Paid`, `Get`, `Invoices`;
  - `Tick`, which closes and renews months and moves the lifecycle along.
- **Errors:** `budget.ErrInvalid` is a caller's mistake (usage recorded on an hourly item, an "upgrade" to a smaller band, an unknown policy); the engine's sentinels name the rest.
- **Events:** each one is stored in `CapitalBudgetEvents` and, optionally, handed to a `Publisher` in its transaction. Without a publisher, run `Relay(ctx, limit, fn)` on a timer: it hands events to `fn` oldest first and marks each published once `fn` succeeds, so `fn` must be idempotent.
- **Charging:** the host charges cards on `budget.charge.due`. Its reasons are renewal, upgrade, conversion, addon, overage and overage_close, and each carries an idempotency key.
- **Tests:** they need `CAPITAL_TEST_DB_URL`.

**Catalogue files.** A product writes its catalogue as JSON and loads it with `budget.ParseCatalog`: amounts are decimal strings in dollars (`"0.006"`, `"17"`), an hourly item's amounts are per month of 730 hours, costs, fees and margins sit beside prices, and unknown fields are refused. `Validate` also requires a price in every currency the catalogue names (NGN for every item and band once one has it). To check a file and print it for review, with each item's break-even and the margin it really earns:

```bash
go run github.com/thescaffold/gox-apps/libs/capital/budget/cmd/catalog catalog.json
```

**`budget.Meter`** is what a product's services call: `Record`, `Reserve`, `Release`, `Start`, `Stop` and `Check`. The engine implements it in the process that holds capital's database; **`budget/client`** implements it over capital's internal routes, signed with `HMAC_KEY`, for every other service. Its errors match the engine's by code (`errors.Is(err, client.ErrCardRequired)`).

**`app/budgets`** (`BudgetModule`, in `AppModule`) serves the engine:

| Route | Guard | |
|---|---|---|
| `GET /budget/catalog` | public | items on sale and bands on offer; no costs, no hidden bands |
| `GET /budget`, `GET /budget/invoices`, `POST /budget/check` | caller | the token's workspace |
| `POST /budget/subscribe`, `/upgrade`, `/downgrade`, `PUT /budget/policy`, `POST /budget/addons`, `DELETE /budget/addons/:budget`, `PUT /budget/holds` (a pack on or off: `{product, sku, qty}`) | caller + authorizer | billing changes |
| `PUT /budget/currency` (`{product, currency}`) | caller + authorizer | moves a budget nobody has paid for yet (a trial, a free band) to another currency; `state` (409) once a card, wallet money, an open charge or an add-on ties it to the old one |
| `GET /budget/card` | caller | the workspace's card (brand, last 4, expiry), or null |
| `POST /budget/card/start` (`{product, currency?, email?, name?}`), `POST /budget/card/confirm` (`{product, reference}`) | caller + authorizer | save a card: see below |
| `GET /budget/admin/catalog`, `GET /budget/admin/workspaces/:workspace` | admin | costs, fees, break-even, actual margin; any workspace |
| `POST /budget/internal/{record,reserve,release,start,stop,check,card,renewal-failed,paid,tick}` | internal | products' services, the payment flow, a cron job |

The host, before it boots:
- **`budgets.Register(catalogs...)`** adds its catalogues (validated). With one product, `product` may be left out of every call.
- **`budgets.SetAuthorizer(fn)`** says who may change a workspace's billing. Until it is set, any caller may read their own workspace's billing and **nobody may change it**: only the product knows its owners and admins.
- **`budgets.SetPublisher(p)`** (optional) sends events into the host's bus in their transaction.
- **`budgets.Engine(db)`** gives the host the same engine for the jobs that are its to schedule: `Tick` every few minutes (or a cron job on `/budget/internal/tick`) and `Relay` when it set no publisher.

**`budget/collect`** charges what the engine says is due (`budget.charge.due`) to the workspace's saved card, through capital's providers, and tells the engine the outcome:
- **Queueing:** `Enqueue` is an `engine.Publisher`. With `budgets.SetCollector(c)`, charges are queued in the engine's own transaction. Without a collector, use `Relay(ctx, n, c.Handler(ctx))`.
- **Charging:** `Run(ctx, n)` charges what is due; several runners can run at once.
- **Outcomes:**
  - A paid charge resumes a workspace in grace, once nothing it owes is still declined.
  - A decline starts the grace. It is tried again 1, 3, 5 and 7 days later, then every 2 days until the workspace is deleted, when the charge becomes void.
  - No answer, or a pending charge, is asked about again later. A provider that can say what became of it (`payment.ChargeReader`: Stripe, Paystack) is asked that, and the charge is sent again, under the same reference, only when it never arrived. So the card is charged once, even if the customer changes it meanwhile.
  - After a decline the next try has a new reference (`…-2`, `…-3`): Paystack answers a used one with its first outcome.
- **Cards:** `Cards` finds the workspace's card. `AccountCards` uses capital's saved cards; Origine supplies its own.
- **Events:** `budget.charge.paid`, `budget.charge.declined` and `budget.charge.void`, for the product's emails.
- **Routes:** `GET /budget/charges` (caller) and `POST /budget/internal/collect` (a cron job, every minute or so). The internal card hook also makes unpaid charges due again.
- **Tax:** none is added. Stripe Tax stays off (D-284).

**Saving a card** (`app/budgets`, for products with no card flow of their own):
- **Providers:** `budgets.SetCardProviders(client, providers...)` before boot. `budgets.CardProvidersFromEnv()` reads `PAYMENTS_FAKE`, else Stripe (`STR_SECRET_KEY`, `STR_PUBLIC_KEY`) for USD and Paystack (`PSK_SECRET_KEY`, `PSK_PUBLIC_KEY`) for NGN. Give the collector the same: `collect.New(db, e, collect.AccountCards{DB: db}, client, budgets.CardProviders()...)`.
- **Start:** `POST /budget/card/start` opens a card check that keeps no money, with the provider that takes the workspace's currency: Stripe Checkout in setup mode, or Paystack's ₦100 charge, given back on confirm. It answers with the reference, Stripe's client secret, the publishable key, `check` (`setup` or `refund`) and the amount. The check is opened on the workspace's own provider customer, so two workspaces with one billing email never share cards.
- **Step-up:** `budgets.SetStepUp(fn)` makes a card check ask the host first whether the caller has just confirmed it is them (a fresh MFA code; the token comes in the `X-Step-Up` header). The hook returns nil, `budgets.ErrStepUpRequired` (answered `403 step_up_required`), `budgets.ErrStepUpTOTPRequired` (`403 step_up_totp_required`), or another error (`503 step_up_unavailable`). Without it no step-up is asked. In the browser, provide `BUDGET_STEP_UP` (`{ confirm({purpose, totp}) → token | null }`): the card asks for it only when the server refuses, and sends the check again with the token.
- **Confirm:** after the provider's page, `POST /budget/card/confirm` verifies the check (only the workspace that opened it may), saves the card as the workspace's primary card where `AccountCards` finds it, converts a trial (`Engine.AddCard`) and tries unpaid charges again. A decline is `402 card_declined`; no answer from the provider is `503 provider_unavailable` (try again). Confirming twice gives the card again.
- **Refunds:** if giving back a Paystack check fails, the card is still saved; the collect run tries the refund again. A check that was paid but not confirmed within an hour is given back too, and saves no card. A host that doesn't serve `/budget/internal/collect` calls `budgets.RetryRefunds` on a timer.

Errors come back with stable codes: `card_required` (402), `no_subscription` (404), `subscribed` (409), `state` (409), `deleted` (410), `invalid` (400), `not_configured` (503).

## Development

```bash
go test ./...
go build ./...
```

The Postgres tests (bus handlers, the charge leg) need `CAPITAL_TEST_DB_URL`, a scratch database; they skip without it. Provider tests run against `httptest` stand-ins, with no keys or network.
