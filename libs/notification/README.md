# notification

Go/Goose microservice for multi-channel notification delivery.

## Overview

`notification` stores notification templates, rules, messages, and delivery logs. The `pkg/provider` sub-package implements actual delivery via any SMTP server, Mailgun, Zoho Mail and Cloudflare (email), Termii and Africa's Talking (SMS), in-app web messages, and a stub mobile channel. Templates are rendered with Mustache before dispatch.

## Endpoints

| Method | Path | Description |
|--------|------|-------------|
| GET/POST/PATCH/DELETE | `/logs` | NotificationLog CRUD |
| GET/POST/PATCH/DELETE | `/messages` | Message CRUD |
| GET/POST/PATCH/DELETE | `/rules` | Rule CRUD |
| GET/POST/PATCH/DELETE | `/templates` | Template CRUD |

## Entities

- **Log** — userId, channel, templateId, ruleId, status, meta
- **Message** — userId, title, body, type, status
- **Rule** — userId, channel, enabled, meta
- **Template** — key, group, subject, body (Mustache), channels, status

## Provider Package

`pkg/provider.ProviderService.Send(log)`:
1. Looks up the Template by `log.Key` + `log.Group`
2. Resolves notification rules for the user
3. Renders the template body with Mustache using `log.Data`
4. Dispatches to enabled channels: email (SMTP/Mailgun/Zoho/Cloudflare), web (Message record), SMS (Termii, Africa's Talking), mobile (stub)
5. Updates the Log record with delivery status: per channel, the provider that took it and the error when one failed

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `GROUP_NAME` | — | Templates are looked up by (`key`, `group` = this value) |
| `NOTIFICATION_DEFAULT_PROVIDER` | `mailgun` | `smtp`, `mailgun`, `zoho` or `cloudflare` for email; `termii` or `africastalking` for SMS. `NOTIFICATION_EMAIL_DEFAULT_PROVIDER` / `NOTIFICATION_SMS_DEFAULT_PROVIDER` override it per channel |
| `MAILGUN_BASE_URL` | — | e.g. `https://api.mailgun.net` |
| `MAILGUN_DOMAIN` | — | Mailgun sending domain |
| `MAILGUN_TOKEN` | — | Mailgun private API key |
| `MAILGUN_FROM` | — | Sender address |
| `ZOHO_BASE_URL`, `ZOHO_TOKEN`, `ZOHO_FROM_EMAIL`, `ZOHO_FROM_NAME` | — | Zoho Mail |
| `CLOUDFLARE_BASE_URL`, `CLOUDFLARE_ACCOUNT_ID`, `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_FROM_EMAIL`, `CLOUDFLARE_FROM_NAME` | — | Cloudflare Email Service |
| `NOTIFICATION_SMTP_*` | — | The SMTP provider; see below |
| `NOTIFICATION_SEAL_KEY` | `HMAC_KEY` | The key that seals a message's codes and links until it is delivered; the same on every process |

## SMTP

`NOTIFICATION_EMAIL_DEFAULT_PROVIDER=smtp` sends through any SMTP server (standard library only):

| Variable | Default | Description |
|----------|---------|-------------|
| `NOTIFICATION_SMTP_HOST` | — | The server (required) |
| `NOTIFICATION_SMTP_PORT` | 587, 465 or 25 | By TLS mode |
| `NOTIFICATION_SMTP_TLS` | `starttls` (`implicit` on port 465) | `starttls`: STARTTLS is required, never opportunistic. `implicit`: TLS from the first byte. `none`: plain text, only for a local relay |
| `NOTIFICATION_SMTP_CA_FILE` | — | PEM certificates trusted besides the system's |
| `NOTIFICATION_SMTP_AUTH` | `plain` with a username, else `none` | `plain` or `login`, over TLS only (refused with `TLS=none`), or `none` |
| `NOTIFICATION_SMTP_USERNAME`, `NOTIFICATION_SMTP_PASSWORD` | — | The sign-in |
| `NOTIFICATION_SMTP_FROM_EMAIL`, `NOTIFICATION_SMTP_FROM_NAME` | — | The sender (the address is required) |
| `NOTIFICATION_SMTP_HELO_NAME` | this host's name | The EHLO name |
| `NOTIFICATION_SMTP_CONNECT_TIMEOUT_SECS`, `NOTIFICATION_SMTP_SEND_TIMEOUT_SECS` | 10, 30 | Connecting, TLS and sign-in; handing over one message |

Each message has `From` (address and name), `To`, `Subject`, `Date`, `Message-ID`, and a text and an HTML part (`multipart/alternative`; a template that gives HTML only gets a text part made from it). Errors name the step that failed (`settings`, `dns`, `connect`, `tls`, `ehlo`, `auth`, `sender`, `recipient`, `message`) and never carry the password. `provider.CheckSMTP(ctx, cfg)` connects, says EHLO, starts TLS and signs in, then quits without sending: a host's health check.

The integration test runs against Mailpit with STARTTLS and a sign-in required:

```sh
docker create --name mailpit -p 127.0.0.1:1025:1025 -p 127.0.0.1:8025:8025 \
  -e MP_SMTP_TLS_CERT=/certs/cert.pem -e MP_SMTP_TLS_KEY=/certs/key.pem -e MP_SMTP_REQUIRE_STARTTLS=true \
  -e MP_SMTP_AUTH="relay@example.test:Mailpit-Pa55" axllent/mailpit:v1.21.8
docker cp ./certs/. mailpit:/certs/ && docker start mailpit   # a certificate for 127.0.0.1
NOTIFICATION_SMTP_TEST_ADDR=127.0.0.1:1025 NOTIFICATION_SMTP_TEST_API=http://127.0.0.1:8025 \
  NOTIFICATION_SMTP_TEST_CA_FILE=./certs/cert.pem NOTIFICATION_SMTP_TEST_USERNAME=relay@example.test \
  NOTIFICATION_SMTP_TEST_PASSWORD=Mailpit-Pa55 go test -run Mailpit ./pkg/provider/
```

## Codes and tokens stay out of storage

A log's data is redacted before it is written (`Log.BeforeCreate`, so every insert path): one-time codes, tokens and the links that carry them never reach `NotificationLogs`, the in-app `NotificationMessages` (rendered from the redacted data), or the queue's jobs (which carry only the log's reference). What support needs stays: the template, the recipient (`owner`), the status, the provider, the error and the times.

- **Which fields.** A field the caller marks secret — the payload's `"secret": ["pairing", "account.code"]` (a name matches at any depth; a dotted path from the root) — and, by default, any whose name says so: `code`, `otp`, `passcode`, `pin`, `token`, `password`, `secret`, `hashed`, `signature`, names ending in `token`, `secret`, `password`, `otp` (`resetToken`, `client_secret`), codes named for a purpose (`verificationCode`, `resetCode`), and sign-in links (`magicLink`, `resetUrl`, `ackUrl`). Any URL in the data, under any name, loses its token-like path segments (20 or more characters with a digit or mixed case; UUIDs stay) and its secret query values.
- **Until delivery.** The original data is sealed (AES-256-GCM, bound to the log's reference) in `NotificationLogs.sealed` with a key from `NOTIFICATION_SEAL_KEY`, else `HMAC_KEY`, so a worker can send what the web process stored. It is emptied once every channel delivered; a failed message keeps it for the retry. A process whose key differs records the failure rather than mailing placeholders. With neither key set, a key is made per process and a warning logged.
- **Rows written before.** The `ScrubNotificationSecrets` migration redacts existing logs' and messages' data, takes their secrets out of the rendered text, and drops the whole-log copies from queued jobs.

## Delivering one notification and knowing the outcome

The `apps.notification.message.new` event is fire-and-forget. A host that needs
to know whether the message went out calls the service directly:

```go
if svc := app.Service(); svc != nil {           // nil until the module is declared
    err := svc.Deliver(map[string]any{
        "reference": "approval-123-user-9",      // makes a retry safe
        "key": "approval-requested", "userId": "user-9", "subject": "…",
        "channels": []string{"web", "email"},
        "data": map[string]any{"owner": "ada@example.com", "name": "Ada"},
    })
}
```

`Deliver` returns an error unless every requested channel delivered. A reference
that was delivered is not sent twice; one that failed is sent again on the same
log row and its in-app message is not duplicated. `NewAppService(db, provider.NewService(db, hmacKey))`
builds the service without the DI container.

## Module

```go
import "github.com/thescaffold/gox-apps/libs/notification/app"

app.AppModule{}
```

## Development

```bash
go test ./...
go build ./...
```

## Provider failover and the capture driver

A channel's provider setting may list several providers, tried in order:

```
NOTIFICATION_SMS_DEFAULT_PROVIDER=termii,africastalking
NOTIFICATION_EMAIL_DEFAULT_PROVIDER=zoho,mailgun
```

A provider that fails `NOTIFICATION_BREAKER_FAILS` times in a row (default 3) is skipped for `NOTIFICATION_BREAKER_COOLDOWN_SECS` (default 60), then given one trial. If every circuit is open the first provider is still tried, so a message is never dropped silently. A single name behaves as before. Hosts can add providers with `provider.RegisterEmailProvider` / `RegisterSMSProvider`. `provider.RegisterEmailSender(name, func(ctx, msg) error)` adds an email provider that says why a message did not go (an API's refusal, a suspended account); the reason reaches the log. A provider name that is neither built in nor registered fails with `ErrUnknownProvider` (it used to go out through Mailgun), so a list such as `envelope,smtp` moves on to SMTP when the host has not installed `envelope`.

### SMS outcomes, and never sending twice

An SMS attempt ends in one of three ways. **Taken**: the provider said so. **Refused**: it answered 4xx or named a reason, or could not be reached at all; the next provider is always tried. **Unknown**: it was reached but timed out, broke off, answered 5xx or gave an answer that cannot be read, so the message may have gone (`provider.OutcomeUnknown(err)`).

After an unknown outcome the next provider is tried by default, which can send a message twice: right for a sign-in code, which must arrive. A host that sends with `SendSMS` sets `Once` on a message that must not go out twice, and failover then stops there. Unknown outcomes count towards the circuit breaker, so a provider that keeps timing out is passed over after a few messages either way.

`TERMII_CHANNEL` picks Termii's route (default `generic`; `dnd` also reaches numbers on the do-not-disturb list, once Termii enables it for the account). `provider.RegisterSMSSender(name, func(ctx, msg) error)` adds an SMS provider that says why a message did not go.

### SMS size, a gate, and a host's own queue

- `pkg/sms`: `Measure(text)` answers the encoding (GSM-7 or UCS-2) and the number of parts a text is billed as. `Fold(text)` writes it in GSM-7 where little is lost ("Ọláolúwa" becomes "Olaoluwa"); letters of another script are kept, with their marks and vowel signs.
- `provider.SetSMSGate(func(ctx, provider.SMSRequest) error)` asks the host before every SMS a notification sends: a budget, or a limit per number. Its error is recorded and nothing is sent. No gate is set by default.
- `ProviderService.SendSMS(ctx, msg)` sends one SMS now with failover, with no log row and no gate, for a host that keeps its own queue.

### Extra email headers

`EmailMessage.Headers` carries extra headers such as `List-Unsubscribe` and `List-Unsubscribe-Post`. A notification asks for them with an `emailHeaders` object in its data. SMTP and Mailgun send them; a registered sender gets them on the message. `provider.SafeHeaders` drops invalid names, line breaks, and the headers the sender writes itself (From, To, Cc, Bcc, Subject, Date, Message-ID, Content-Type and so on), so none can add a recipient or replace one.

### Delivery jobs when the app is not wired

The `queue/apps/notification` job fails with `ErrNotWired` in a process where the notification app (or its storage) is not registered, so the queue retries it instead of counting it delivered. An `apps.notification.message.new` event that arrives there is logged as an error.

`NOTIFICATION_DEFAULT_PROVIDER=capture` (or a channel override) stores messages in memory instead of sending them, so tests can read OTPs and links. It is refused when `NODE_ENV` or `APP_ENV` is `production`. `GET /capture?to=&limit=` returns them, newest first, only when `NOTIFICATION_CAPTURE_TOKEN` is set, the request carries it as `X-Capture-Token`, and the process is not production (otherwise 404).
