package auth

import (
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

// NewDeviceNoticeEnv turns on the new-sign-in notice: the first time a person
// signs in from a device they never used, and they have used another, they
// are told (template new-sign-in, data device, when, ip, link), so a sign-in
// that was not theirs is noticed.
const NewDeviceNoticeEnv = "IDENTITY_NEW_DEVICE_NOTICE"

func newDeviceNotice() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(NewDeviceNoticeEnv)), "true")
}

// knowDevice makes deviceID one the person is known to use, so that no notice is sent about it.
func (c *AuthController) knowDevice(userID, deviceID string) {
	if c.db == nil || userID == "" || deviceID == "" || !newDeviceNotice() {
		return
	}
	now := time.Now().UTC()
	c.db.DB.Exec(`INSERT INTO "IdentityKnownDevices" ("user_id", "device_id", "first_seen_at", "last_seen_at") VALUES (?, ?, ?, ?)
		ON CONFLICT ("user_id", "device_id") DO NOTHING`, userID, deviceID, now, now)
}

// noteDevice records that userID signed in from deviceID, and tells them when
// it is a device they never used before and not their first.
func (c *AuthController) noteDevice(userID, deviceID, clientID, ip string) {
	if c.db == nil || userID == "" || deviceID == "" || !newDeviceNotice() {
		return
	}
	var known, prior int64
	c.db.DB.Raw(`SELECT count(*) FROM "IdentityKnownDevices" WHERE "user_id" = ? AND "device_id" = ?`, userID, deviceID).Scan(&known)
	c.db.DB.Raw(`SELECT count(*) FROM "IdentityKnownDevices" WHERE "user_id" = ?`, userID).Scan(&prior)
	now := time.Now().UTC()
	c.db.DB.Exec(`INSERT INTO "IdentityKnownDevices" ("user_id", "device_id", "first_seen_at", "last_seen_at") VALUES (?, ?, ?, ?)
		ON CONFLICT ("user_id", "device_id") DO UPDATE SET "last_seen_at" = EXCLUDED."last_seen_at"`, userID, deviceID, now, now)
	if known > 0 || prior == 0 || c.tracker == nil {
		return
	}
	u, _ := c.userEntity.First(`"id" = ?`, userID)
	if u == nil {
		return
	}
	channel, to := "email", u.Email
	if !strings.Contains(to, "@") {
		channel, to = "sms", ""
		if u.Phone != nil {
			to = *u.Phone
		}
	}
	if to == "" {
		return
	}
	device := "A new device"
	if d, _ := c.deviceEntity.First(`"id" = ?`, deviceID); d != nil && d.Agent != nil {
		if b, o := describeAgent(*d.Agent); b != "" && o != "" {
			device = b + " on " + o
		} else if b+o != "" {
			device = b + o
		}
	}
	c.tracker.Message("apps.notification.message.new", map[string]any{
		"reference": "new-sign-in-" + uuid.NewString(),
		"userId":    userID,
		"clientId":  clientID,
		"key":       "new-sign-in",
		"channels":  []string{channel},
		"data":      map[string]any{"owner": to, "device": device, "when": now.Format("2 January 2006 at 15:04 UTC"), "ip": ip, "link": publicBaseURL()},
		"subject":   "New sign-in to your account",
		"type":      "security",
		"priority":  "high",
		"scope":     "user",
	})
}
