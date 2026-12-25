package provider

import (
	"context"
	"fmt"
	"os"

	ntxhttp "github.com/thescaffold/gox-packages/libs/core/http"
)

type AfricastalkingProvider struct {
	client *ntxhttp.Client `inject:""`
}

func (p *AfricastalkingProvider) Email(_ EmailMessage) bool { return false }

func (p *AfricastalkingProvider) SMS(msg SMSMessage) bool {
	return p.Send(context.Background(), msg) == nil
}

// Send posts to Africa's Talking bulk SMS: POST /messaging/bulk (JSON), apiKey header. A 2xx
// carries {"SMSMessageData": {"Recipients": [{"status": "Success", "statusCode": 101, ...}]}}: 100,
// 101 and 102 are taken (processed, sent, queued), a 500 or 501 is its own failure, which does not
// say whether the message went, and the rest are refusals.
func (p *AfricastalkingProvider) Send(ctx context.Context, msg SMSMessage) error {
	from := os.Getenv("AFRICASTALKING_SENDER_ID")
	if msg.From != "" {
		from = msg.From
	}
	body, err := postSMS(ctx, p.client, os.Getenv("AFRICASTALKING_BASE_URL")+"/messaging/bulk", map[string]any{
		"username":     os.Getenv("AFRICASTALKING_USERNAME"),
		"message":      msg.Text,
		"senderId":     from,
		"phoneNumbers": []string{msg.To},
		"bulkSMSMode":  1,
	}, map[string]string{"apiKey": os.Getenv("AFRICASTALKING_API_KEY")})
	if err != nil {
		return fmt.Errorf("africastalking: %w", err)
	}
	data, ok := body["SMSMessageData"].(map[string]any)
	if !ok {
		return fmt.Errorf("africastalking: %w: no message data in its answer", ErrOutcomeUnknown)
	}
	recipients, _ := data["Recipients"].([]any)
	if len(recipients) == 0 {
		why, _ := data["Message"].(string)
		return fmt.Errorf("africastalking: refused: %s", brief(why))
	}
	rec, _ := recipients[0].(map[string]any)
	status, _ := rec["status"].(string)
	code, _ := rec["statusCode"].(float64)
	switch {
	case status == "Success" || (code >= 100 && code <= 102):
		return nil
	case code == 500 || code == 501 || (status == "" && code == 0):
		return fmt.Errorf("africastalking: %w: %s", ErrOutcomeUnknown, brief(status))
	}
	return fmt.Errorf("africastalking: refused with %.0f: %s", code, brief(status))
}

func (p *AfricastalkingProvider) Mobile(_ MobileMessage) bool { return false }
