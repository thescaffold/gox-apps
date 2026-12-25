package provider

import (
	"context"
	"fmt"
	"os"
	"strings"

	ntxhttp "github.com/thescaffold/gox-packages/libs/core/http"
)

type TermiiProvider struct {
	client *ntxhttp.Client `inject:""`
}

func (p *TermiiProvider) Email(_ EmailMessage) bool { return false }

func (p *TermiiProvider) SMS(msg SMSMessage) bool { return p.Send(context.Background(), msg) == nil }

// Send sends msg on the route named by TERMII_CHANNEL (default "generic"). Generic does not reach
// numbers on the do-not-disturb list; "dnd" does, once Termii has enabled it for the account.
func (p *TermiiProvider) Send(ctx context.Context, msg SMSMessage) error {
	from := os.Getenv("TERMII_SENDER_ID")
	if msg.From != "" {
		from = msg.From
	}
	channel := os.Getenv("TERMII_CHANNEL")
	if channel == "" {
		channel = "generic"
	}
	body, err := postSMS(ctx, p.client, os.Getenv("TERMII_BASE_URL")+"/api/sms/send", map[string]any{
		"to":      strings.TrimPrefix(msg.To, "+"), // Termii's international format has no plus
		"from":    from,
		"sms":     msg.Text,
		"type":    "plain",
		"channel": channel,
		"api_key": os.Getenv("TERMII_API_KEY"),
	}, nil)
	if err != nil {
		return fmt.Errorf("termii: %w", err)
	}
	switch code, _ := body["code"].(string); code {
	case "ok":
		return nil
	case "":
		return fmt.Errorf("termii: %w: no code in its answer", ErrOutcomeUnknown)
	default:
		why, _ := body["message"].(string)
		return fmt.Errorf("termii: refused with %s: %s", brief(code), brief(why))
	}
}

func (p *TermiiProvider) Mobile(_ MobileMessage) bool { return false }
