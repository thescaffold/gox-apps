package tests

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	notificationtemplate "github.com/thescaffold/gox-apps/libs/notification/app/template"
	"github.com/thescaffold/gox-apps/libs/notification/pkg/provider"
	"gorm.io/gorm"
)

// A security message (a sign-in code) goes out on the channel asked for,
// whatever a person's preferences say. Before, identity's phone sign-in code
// (POST /otp, type security, channel sms) was dropped: no default preference
// allows SMS. Other messages still follow the preferences (web and email by
// default, so no SMS).

func seedCodeTemplate(t *testing.T, db *gorm.DB, key string) {
	t.Helper()
	email, sms := "<p>Your code is {{code}}</p>", "Your code is {{code}}"
	tpl := notificationtemplate.Template{Group: "deliver-test", Key: key, Email: &email, Sms: &sms}
	tpl.Id = uuid.NewString()
	if err := db.Create(&tpl).Error; err != nil {
		t.Fatal(err)
	}
}

func smsTo(to string) []provider.Captured {
	out := []provider.Captured{}
	for _, c := range provider.Captures(to, 10) {
		if c.Channel == "sms" {
			out = append(out, c)
		}
	}
	return out
}

func codeBySMS(t *testing.T, typ string) ([]provider.Captured, error) {
	t.Helper()
	svc, db, _ := deliverFixture(t)
	t.Setenv("NOTIFICATION_SMS_DEFAULT_PROVIDER", "capture")
	t.Setenv("NOTIFICATION_CAPTURE_TOKEN", "test-capture")
	key := "code-" + uuid.NewString()[:8]
	seedCodeTemplate(t, db, key)
	phone := "+23480" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	err := svc.Deliver(map[string]any{
		"reference": "ref-" + uuid.NewString(), "key": key, "userId": "u-" + uuid.NewString()[:8],
		"subject": "Your code", "channels": []string{"sms"}, "type": typ,
		"data": map[string]any{"owner": phone, "code": "482913"},
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(smsTo(phone)) == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	return smsTo(phone), err
}

func TestDeliver_ASecurityCodeGoesBySMSWithoutAPreference(t *testing.T) {
	got, err := codeBySMS(t, provider.TypeSecurity)
	if err != nil || len(got) != 1 || got[0].Text != "Your code is 482913" {
		t.Fatalf("captured %+v, %v; want one SMS with the code", got, err)
	}
}

func TestDeliver_OtherMessagesStillFollowPreferences(t *testing.T) {
	got, err := codeBySMS(t, "news")
	if len(got) != 0 {
		t.Fatalf("an SMS went out without a preference allowing it: %+v", got)
	}
	if err == nil {
		t.Fatal("a message sent on no channel was reported delivered")
	}
}

// A host's gate can hold back an SMS; the reason is on the notification.
func TestDeliver_AGateRefusesAnSMS(t *testing.T) {
	provider.SetSMSGate(func(context.Context, provider.SMSRequest) error { return errors.New("over the limit") })
	defer provider.SetSMSGate(nil)
	svc, db, _ := deliverFixture(t)
	t.Setenv("NOTIFICATION_SMS_DEFAULT_PROVIDER", "capture")
	key := "code-" + uuid.NewString()[:8]
	seedCodeTemplate(t, db, key)
	phone := "+23480" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	err := svc.Deliver(map[string]any{
		"reference": "ref-" + uuid.NewString(), "key": key, "userId": "u-" + uuid.NewString()[:8], "subject": "Your code",
		"channels": []string{"sms"}, "type": provider.TypeSecurity, "data": map[string]any{"owner": phone, "code": "482913"},
	})
	if err == nil || !strings.Contains(err.Error(), "over the limit") || len(smsTo(phone)) != 0 {
		t.Fatalf("%v, sent %+v", err, smsTo(phone))
	}
}
