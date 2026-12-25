package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cbroglie/mustache"
	notificationlog "github.com/thescaffold/gox-apps/libs/notification/app/log"
	notificationmessage "github.com/thescaffold/gox-apps/libs/notification/app/message"
	notificationrule "github.com/thescaffold/gox-apps/libs/notification/app/rule"
	notificationtemplate "github.com/thescaffold/gox-apps/libs/notification/app/template"
)

type ProviderService struct {
	templateEntity *notificationtemplate.TemplateEntity `inject:""`
	ruleEntity     *notificationrule.RuleEntity         `inject:""`
	logEntity      *notificationlog.LogEntity           `inject:""`
	messageEntity  *notificationmessage.MessageEntity   `inject:""`
	mailgun        *MailgunProvider                     `inject:""`
	zoho           *ZohoProvider                        `inject:""`
	cloudflare     *CloudflareProvider                  `inject:""`
	termii         *TermiiProvider                      `inject:""`
	africastalking *AfricastalkingProvider              `inject:""`
	smtp           *SMTPProvider                        `inject:""`

	// Identity is an optional context enricher. When set, every template render
	// receives {user, address, preference, organization, now} alongside the raw
	// event data — mirroring ntx-apps/libs/notification/src/pkg/provider/provider.service.ts
	// lines 75-187. nil ⇒ render with raw data only (back-compat).
	Identity IdentityFetcher

	// queuePusher, when non-nil, is preferred over synchronous Send by Dispatch.
	queuePusher QueuePusher
}

// SetIdentity wires (or replaces) the IdentityFetcher used for context
// enrichment. Safe to call before or after DI; not goroutine-safe.
func (s *ProviderService) SetIdentity(f IdentityFetcher) { s.Identity = f }

// Send processes a notification log: looks up the template, renders it, and
// dispatches to each requested channel, then updates the log with results.
func (s *ProviderService) Send(log *notificationlog.Log) {
	if log.UserId == nil || *log.UserId == "" {
		return
	}

	groupName := GroupName()
	tmpl, err := s.templateEntity.First(
		`"key" = ? AND "group" = ?`, log.Key, groupName,
	)
	if (err != nil || tmpl == nil) && groupName != "" {
		// Templates stored while GROUP_NAME was unset sit under the empty group.
		tmpl, err = s.templateEntity.First(`"key" = ? AND "group" = ?`, log.Key, "")
	}
	if err != nil || tmpl == nil {
		return
	}

	var channels []string
	if err := json.Unmarshal(log.Channels, &channels); err != nil || len(channels) == 0 {
		return
	}

	// data is what the message is sent with, codes and links included (the
	// sealed original); public is what may be stored or shown (D-130): the
	// in-app message is rendered from it.
	full, openErr := log.Opened()
	var data, public map[string]any
	if full != nil {
		_ = json.Unmarshal(full, &data)
	}
	if data == nil {
		data = map[string]any{}
	}
	publicRaw := log.Public()
	if publicRaw != nil {
		_ = json.Unmarshal(publicRaw, &public)
	}
	if public == nil {
		public = map[string]any{}
	}

	to := ""
	if v, ok := data["owner"].(string); ok && v != "" {
		to = v
	}
	if to == "" && s.Identity != nil && log.UserId != nil {
		// TS: to = data?.owner ?? user?.ref — fall back to the resolved user's ref.
		if uc, err := s.Identity.FetchByUserId(*log.UserId); err == nil && uc != nil {
			if ref, ok := uc.User["ref"].(string); ok {
				to = ref
			}
		}
	}
	if to == "" {
		return
	}

	var notification map[string]any
	rule, err := s.ruleEntity.First(
		`"group" = ? AND "key" = ?`, "subscription", to,
	)
	if err == nil && rule != nil {
		_ = json.Unmarshal(rule.Rules, &notification)
	}

	// Enrich the render context with identity-resolved user/address/preference/organization,
	// plus a `now` block of formatted timestamps. Falls back to raw data when no
	// IdentityFetcher is wired or the lookup returns nil.
	enrichRenderContext(data, s.Identity, log, to)
	enrichRenderContext(public, s.Identity, log, to)

	var results []map[string]any
	for _, channel := range channels {
		if channel == "" {
			continue
		}

		// TS always restricts to typeChannels: the subscription rule's value when
		// the log type is present in it, else defaultMessageTypeChannels(type)
		// (= web,email). A channel outside that set is skipped — so e.g. sms is
		// dropped when there is no rule, matching TS.
		logType := ""
		if log.Type != nil {
			logType = *log.Type
		}
		var typeChannels []string
		if logType == TypeSecurity {
			// A security message (a sign-in or verification code) goes out on the
			// channels asked for: a person cannot switch off the codes that protect
			// their account, and a phone's code only exists by SMS, which no default
			// preference allows.
			typeChannels = channels
		} else if v, ok := notification[logType]; ok {
			typeChannels = channelList(v)
		} else {
			typeChannels = defaultMessageTypeChannels()
		}
		if !containsStr(typeChannels, channel) {
			continue
		}

		templateValue := s.templateField(tmpl, channel)
		if templateValue == "" {
			continue
		}

		provider := resolveProvider(channel)

		render := func(d map[string]any) string {
			out, err := mustache.Render(templateValue, d)
			if err != nil {
				return templateValue
			}
			return out
		}

		result := map[string]any{"channel": channel}
		var used string
		var sendErr error
		switch channel {
		case "email", "sms":
			if openErr != nil {
				// sending the redacted placeholders would mail a broken code
				sendErr = openErr
				break
			}
			rendered := render(data)
			if channel == "email" {
				used, sendErr = s.emailProviderErr(provider, EmailMessage{To: to, Subject: log.Subject, HTML: rendered, Headers: headersFrom(data)})
			} else {
				if sendErr = askSMSGate(context.Background(), log, to, rendered); sendErr != nil {
					break
				}
				used, sendErr = s.smsProviderErr(context.Background(), provider, SMSMessage{To: to, Subject: log.Subject, Text: rendered})
			}
		case "web":
			if !s.saveWebMessage(log, to, render(public), publicRaw) {
				sendErr = errors.New("the in-app message could not be saved")
			}
		case "mobile":
			sendErr = errors.New("the mobile channel is not implemented")
		}
		result["status"] = sendErr == nil
		if used != "" {
			result["provider"] = used
		}
		if sendErr != nil {
			result["error"] = sendErr.Error()
		}
		results = append(results, result)
	}

	resultJSON, _ := json.Marshal(results)
	allOk := len(results) > 0
	for _, r := range results {
		if !r["status"].(bool) {
			allOk = false
			break
		}
	}
	status := "failed"
	if allOk {
		status = "success"
	}
	updated := &notificationlog.Log{Status: &status, Message: resultJSON}
	if tmpl != nil {
		updated.TemplateId = &tmpl.Id
	}
	if allOk && log.Sealed != nil && *log.Sealed != "" {
		// delivered: the sealed codes and links are not needed again
		empty := ""
		updated.Sealed = &empty
		log.Sealed = &empty
	}
	_, _ = s.logEntity.Update(updated, `"id" = ?`, log.Id)
}

// TypeSecurity marks messages that protect an account (sign-in, verification
// and reset codes). They ignore a person's channel preferences.
const TypeSecurity = "security"

// resolveProvider picks the provider for a channel: a channel-specific override
// (NOTIFICATION_EMAIL_DEFAULT_PROVIDER / NOTIFICATION_SMS_DEFAULT_PROVIDER) wins
// over the shared NOTIFICATION_DEFAULT_PROVIDER. Falls back to "mailgun" when
// nothing is configured (matches prior gox behaviour).
func resolveProvider(channel string) string {
	switch channel {
	case "email":
		if v := os.Getenv("NOTIFICATION_EMAIL_DEFAULT_PROVIDER"); v != "" {
			return v
		}
	case "sms":
		if v := os.Getenv("NOTIFICATION_SMS_DEFAULT_PROVIDER"); v != "" {
			return v
		}
	}
	if v := os.Getenv("NOTIFICATION_DEFAULT_PROVIDER"); v != "" {
		return v
	}
	return "mailgun"
}

// emailProvider sends through the configured provider(s); a comma-separated
// list is tried in order with a circuit breaker per provider.
func (s *ProviderService) emailProvider(providerList string, msg EmailMessage) bool {
	_, err := s.emailProviderErr(providerList, msg)
	return err == nil
}

// emailProviderErr is emailProvider that names the provider used and says why
// the message did not go.
func (s *ProviderService) emailProviderErr(providerList string, msg EmailMessage) (string, error) {
	return sendWithFailoverErr("email", providerList, func(name string) error { return s.emailOne(name, msg) })
}

func (s *ProviderService) emailOne(name string, msg EmailMessage) error {
	if f, found := customEmailSenderFor(name); found {
		return f(context.Background(), msg)
	}
	ok := false
	if f, found := customEmailFor(name); found {
		ok = f(msg)
	} else {
		switch name {
		case "smtp":
			return s.smtp.Send(context.Background(), msg)
		case "capture":
			ok = capture(Captured{Channel: "email", To: msg.To, Subject: msg.Subject, Text: msg.Text, HTML: msg.HTML})
		case "zoho":
			ok = s.zoho.Email(msg)
		case "cloudflare":
			ok = s.cloudflare.Email(msg)
		case "mailgun":
			ok = s.mailgun.Email(msg)
		default:
			// A name nothing registered (a provider whose host forgot to
			// install it) fails here rather than going out through Mailgun.
			return fmt.Errorf("%w: %q", ErrUnknownProvider, name)
		}
	}
	if !ok {
		return errRefused(name)
	}
	return nil
}

// smsProvider routes the sms channel to the configured provider(s), mirroring
// TS this.use(provider).sms(message). Only termii, africastalking and capture
// implement sms, so any other name yields false (as mailgun/zoho do in TS);
// with a list, the next provider is tried.
func (s *ProviderService) smsProvider(providerList string, msg SMSMessage) bool {
	_, err := s.smsProviderErr(context.Background(), providerList, msg)
	return err == nil
}

func (s *ProviderService) smsProviderErr(ctx context.Context, providerList string, msg SMSMessage) (string, error) {
	return sendWithFailoverErr("sms", providerList, func(name string) error { return s.smsOne(ctx, name, msg) },
		func(err error) bool { return msg.Once && OutcomeUnknown(err) })
}

func (s *ProviderService) smsOne(ctx context.Context, name string, msg SMSMessage) error {
	if f, ok := customSMSSenderFor(name); ok {
		return f(ctx, msg)
	}
	ok := false
	if f, found := customSMSFor(name); found {
		ok = f(msg)
	} else {
		switch name {
		case "capture":
			ok = capture(Captured{Channel: "sms", To: msg.To, Subject: msg.Subject, Text: msg.Text, HTML: msg.HTML})
		case "termii":
			return s.termii.Send(ctx, msg)
		case "africastalking":
			return s.africastalking.Send(ctx, msg)
		}
	}
	if !ok {
		return errRefused(name)
	}
	return nil
}

// saveWebMessage leaves the in-app message: the rendered web template as its
// body (message, a JSON string) and data.link as its link. It is stored, so it
// gets the public (redacted) data only.
func (s *ProviderService) saveWebMessage(log *notificationlog.Log, to, rendered string, public json.RawMessage) bool {
	// A retry of the same notification must not show the person a second copy.
	if prior, err := s.messageEntity.First(`"reference" = ? AND "user_id" = ?`, log.Reference, derefStr(log.UserId)); err == nil && prior != nil {
		return true
	}
	channel := "web"
	m := &notificationmessage.Message{
		UserId:      log.UserId,
		ClientId:    log.ClientId,
		WorkspaceId: log.WorkspaceId,
		Key:         &log.Key,
		Subject:     &log.Subject,
		Channel:     &channel,
		Type:        log.Type,
		Priority:    log.Priority,
		Theme:       log.Theme,
		Scope:       log.Scope,
		Position:    log.Position,
		Status:      log.Status,
		ReadAt:      log.ReadAt,
		PublishAt:   log.PublishAt,
		ExpireAt:    log.ExpireAt,
	}
	// TS web() persists the Message with reference = log.reference (not a freshly
	// minted to-key-timestamp) and data = log.data.
	m.Reference = &log.Reference
	m.Data = public
	if rendered != "" {
		if b, err := json.Marshal(rendered); err == nil {
			m.Message = b
		}
	}
	if len(public) > 0 {
		var d map[string]any
		if json.Unmarshal(public, &d) == nil {
			if l, ok := d["link"].(string); ok && l != "" {
				m.Link = &l
			}
		}
	}
	return s.messageEntity.Insert(m) == nil
}

func (s *ProviderService) templateField(tmpl *notificationtemplate.Template, channel string) string {
	switch channel {
	case "email":
		if tmpl.Email != nil {
			return *tmpl.Email
		}
	case "sms":
		if tmpl.Sms != nil {
			return *tmpl.Sms
		}
	case "web":
		if tmpl.Web != nil {
			return *tmpl.Web
		}
	case "mobile":
		if tmpl.Mobile != nil {
			return *tmpl.Mobile
		}
	}
	return ""
}

// defaultMessageTypeChannels mirrors TS app.config.ts: every message type maps
// to "web,email".
func defaultMessageTypeChannels() []string { return []string{"web", "email"} }

// channelList normalises a subscription rule value (a comma-joined string or a
// JSON array) into a channel slice, matching TS `typeChannels.includes(channel)`
// over either shape.
func channelList(v any) []string {
	switch t := v.(type) {
	case string:
		parts := strings.Split(t, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	case []any:
		return toStrSlice(t)
	}
	return nil
}

func containsStr(slice []string, s string) bool {
	for _, v := range slice {
		if v == s {
			return true
		}
	}
	return false
}

func toStrSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
