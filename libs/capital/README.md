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
| `FLW_SECRET_KEY`, `FLW_BASE_URL` | Flutterwave | the secret key and API |

**What an answer means** (Stripe and Paystack; see `app/payment/payment.provider.go`):

- `Status: true`, nil error: verified, paid or refunded.
- `Status: false`, nil error: the provider answered and took nothing. A decline carries the provider's reason in `Message` and its code in `Code` (Stripe's `decline_code` or `code`; `declined`, `invalid_request`; `pending` for a charge accepted but not settled, which its webhook confirms later).
- An error (`*payment.ProviderError`: `StatusCode`, `Code`, `Message`, `Temporary()`): no answer settled it (network, 5xx, 429, 409, a refused key). A charge may have happened: retry with the same reference, not a new one. Stripe's charges carry an `Idempotency-Key` (the reference and the card), and Paystack refuses a reference twice (Charge then reports what became of the first attempt), so a retry charges once.

Flutterwave still answers every failure as `Status: false` with a nil error.

**Card checks** (`payment.CardChecker`): save a card for later charges and keep no money. `InitCheck` opens one and says how under `"check"`: `setup` (Stripe Checkout in setup mode, nothing charged) or `refund` (Paystack, which saves a card only with a charge: the browser charges the host's amount and `VerifyCheck` refunds it). `VerifyCheck` answers as `Verify`, with the saved card in `Data`. If a Paystack refund fails the card is still saved, with `Code: "refund_failed"`; call `Refund` (`payment.Refunder`) again.

**One customer per workspace** (`payment.CustomerCardChecker`, Stripe and the Fake): `InitCheck` finds the Stripe customer by billing email, so two workspaces with one email share a customer and its cards. `InitCheckFor(customer, …)` takes the customer id the host keeps for the workspace; with `""` (or a customer Stripe no longer has) it creates one for the workspace and never looks one up by email. The answer's `"customer"` names it: store it and pass it to the next check.

**Webhooks:** `providers.VerifyStripeSignature(header, body, secret, tolerance)` (the `Stripe-Signature` header, the endpoint's whsec_ secret) and `providers.VerifyPaystackSignature(header, body, secret)` (`X-Paystack-Signature`, the secret key) check a webhook's raw body. `SignStripe` and `SignPaystack` make the headers for tests.

**Fakes:** `providers.NewFake(name)` is an in-memory provider for development and tests: no keys, nothing charged. A card email containing `+decline` is declined; `+unreachable` gives a `ProviderError`.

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
  - `RenewalFailed`, `Paid`, `Get`;
  - `Tick`, which closes and renews months and moves the lifecycle along.
- **Events:** each one is stored in `CapitalBudgetEvents` (`Unpublished`, `MarkPublished`) and, optionally, handed to a `Publisher` in its transaction.
- **Charging:** the host charges cards on `budget.charge.due`. Its reasons are renewal, upgrade, conversion, addon, overage and overage_close, and each carries an idempotency key.
- **Tests:** they need `CAPITAL_TEST_DB_URL`.

Still to come: the Goose module and its routes (a staff-only catalogue view, the workspace's billing summary) and a client package for products.

## Development

```bash
go test ./...
go build ./...
```

The Postgres tests (bus handlers, the charge leg) need `CAPITAL_TEST_DB_URL`, a scratch database; they skip without it. Provider tests run against `httptest` stand-ins, with no keys or network.
