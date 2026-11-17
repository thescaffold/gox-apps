package tests

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/google/uuid"
	notificationlog "github.com/thescaffold/gox-apps/libs/notification/app/log"
	"github.com/thescaffold/gox-apps/libs/notification/migrations"
	"github.com/thescaffold/gox-apps/libs/notification/pkg/provider"
	"gorm.io/gorm"
)

// D-130: a verification code, the hashed token and the links carrying them
// reach the person, and no stored row keeps them.

const (
	theCode   = "482915"
	theHashed = "$2a$10$Qm9vVfakeHashForTheGuardTest01"
)

func verificationPayload(key string) map[string]any {
	return map[string]any{
		"reference": "OTP-" + uuid.NewString(), "key": key, "userId": uuid.NewString(), "clientId": "c-1",
		"subject": "Email Verification", "channels": []string{"web", "email"},
		"type": "security", "priority": "medium", "scope": "user",
		// identity's sendVerificationEmail payload
		"data": map[string]any{
			"code": theCode, "ref": "ada@example.test", "owner": "ada@example.test",
			"hashed": theHashed, "token": "%242a%2410%24Qm9vVfakeHashForTheGuardTest01", "source": "register",
			"isRegister": true, "isReset": false, "baseUrl": "https://app.example.test",
		},
	}
}

func seedVerificationTemplate(t *testing.T, db *gorm.DB, key string) {
	t.Helper()
	email := `<p>Your code is {{code}}</p><a href="{{baseUrl}}/verify?token={{token}}&source={{source}}">Verify</a>`
	web := `Code {{code}} sent to {{owner}}`
	if err := db.Exec(`INSERT INTO "NotificationTemplates" ("id","group","key","email","web") VALUES (?,?,?,?,?)`,
		uuid.NewString(), "deliver-test", key, email, web).Error; err != nil {
		t.Fatal(err)
	}
}

// leaks counts the rows of every notification table (and the queue's jobs,
// where there is one) whose text holds a secret.
func leaks(t *testing.T, db *gorm.DB) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, table := range []string{"NotificationLogs", "NotificationMessages", "QueueJobs", "QueueLogs"} {
		var present bool
		db.Raw(`SELECT to_regclass(?) IS NOT NULL`, `"`+table+`"`).Scan(&present)
		if !present {
			continue
		}
		var n int64
		for _, secret := range []string{theCode, "Qm9vVfakeHashForTheGuardTest01"} {
			var c int64
			if err := db.Raw(`SELECT count(*) FROM "`+table+`" t WHERE t::text LIKE ?`, "%"+secret+"%").Scan(&c).Error; err != nil {
				t.Fatal(err)
			}
			n += c
		}
		if n > 0 {
			out[table] = n
		}
	}
	return out
}

func TestSecrets_AVerificationCodeIsSentButNotStored(t *testing.T) {
	t.Setenv("HMAC_KEY", "guard-test-key")
	svc, db, mail := deliverFixture(t)
	key := "verify-" + uuid.NewString()[:8]
	seedVerificationTemplate(t, db, key)
	p := verificationPayload(key)

	if err := svc.Deliver(p); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	sent := mail.sent()
	if len(sent) != 1 || !strings.Contains(sent[0], theCode) || !strings.Contains(sent[0], "Qm9vVfakeHashForTheGuardTest01") {
		t.Fatalf("the email lacks the code or its link: %q", sent)
	}
	if l := leaks(t, db); len(l) > 0 {
		t.Fatalf("stored rows keep the secrets: %v", l)
	}
	var row notificationlog.Log
	if err := db.Where(`"reference" = ?`, p["reference"]).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	_ = json.Unmarshal(row.Data, &data)
	if data["owner"] != "ada@example.test" || data["code"] != "[redacted]" || row.Status == nil || *row.Status != "success" {
		t.Fatalf("the log should keep the recipient and status, not the code: %s %v", row.Data, row.Status)
	}
	if row.Sealed == nil || *row.Sealed != "" {
		t.Fatalf("the sealed values outlived the delivery: %v", row.Sealed)
	}
	var results []map[string]any
	_ = json.Unmarshal(row.Message, &results)
	found := false
	for _, r := range results {
		if r["channel"] == "email" && r["provider"] == "mailgun" && r["status"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("the log does not say which provider sent it: %s", row.Message)
	}
}

// The web process stores and queues; a worker, reading the row back, sends.
func TestSecrets_AWorkerSendsFromTheSealedRow(t *testing.T) {
	t.Setenv("HMAC_KEY", "guard-test-key")
	svc, db, mail := deliverFixture(t)
	key := "verify-" + uuid.NewString()[:8]
	seedVerificationTemplate(t, db, key)
	p := verificationPayload(key)

	pv := provider.NewService(db, "hmac-test-key")
	queued := &recordingPusher{}
	pv.SetQueuePusher(queued)
	l := &notificationlog.Log{Reference: p["reference"].(string), Key: key, Subject: "Email Verification"}
	uid := p["userId"].(string)
	l.UserId = &uid
	l.Channels, _ = json.Marshal([]string{"email"})
	l.Data, _ = json.Marshal(p["data"])
	logs := &notificationlog.LogEntity{Entity: (&sql.Entity[notificationlog.Log]{}).With((&sql.Query{}).With(&sql.Db{DB: db}))}
	logs.OnRegister()
	if err := logs.Insert(l); err != nil {
		t.Fatal(err)
	}
	pv.Dispatch(l)
	if len(queued.logs) != 1 || strings.Contains(string(queued.logs[0].Data), theCode) {
		t.Fatalf("the queued log carries the code: %+v", queued.logs)
	}
	if lk := leaks(t, db); len(lk) > 0 {
		t.Fatalf("stored before sending: %v", lk)
	}

	// the worker: a fresh read of the row
	var row notificationlog.Log
	if err := db.Where(`"reference" = ?`, l.Reference).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	provider.NewService(db, "hmac-test-key").Send(&row)
	if sent := mail.sent(); len(sent) != 1 || !strings.Contains(sent[0], theCode) {
		t.Fatalf("the worker did not send the code: %q", sent)
	}
	if lk := leaks(t, db); len(lk) > 0 {
		t.Fatalf("stored after sending: %v", lk)
	}
	_ = svc
}

// A worker whose key differs cannot open the codes: it says so, and does not
// mail the placeholders.
func TestSecrets_AnotherKeyFailsLoudly(t *testing.T) {
	t.Setenv("HMAC_KEY", "web-key")
	_, db, mail := deliverFixture(t)
	key := "verify-" + uuid.NewString()[:8]
	seedVerificationTemplate(t, db, key)
	p := verificationPayload(key)
	p["channels"] = []string{"email"}

	logs := &notificationlog.LogEntity{Entity: (&sql.Entity[notificationlog.Log]{}).With((&sql.Query{}).With(&sql.Db{DB: db}))}
	logs.OnRegister()
	l := &notificationlog.Log{Reference: p["reference"].(string), Key: key, Subject: "Email Verification"}
	uid := p["userId"].(string)
	l.UserId = &uid
	l.Channels, _ = json.Marshal([]string{"email"})
	l.Data, _ = json.Marshal(p["data"])
	if err := logs.Insert(l); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HMAC_KEY", "worker-key")
	var row notificationlog.Log
	_ = db.Where(`"reference" = ?`, l.Reference).First(&row).Error
	provider.NewService(db, "hmac-test-key").Send(&row)
	if len(mail.sent()) != 0 {
		t.Fatalf("mailed with an unopened seal: %q", mail.sent())
	}
	_ = db.Where(`"reference" = ?`, l.Reference).First(&row).Error
	if row.Status == nil || *row.Status != "failed" || !strings.Contains(string(row.Message), "NOTIFICATION_SEAL_KEY or HMAC_KEY") {
		t.Fatalf("status %v, message %s", row.Status, row.Message)
	}
}

func TestSecrets_ACallerMarksItsOwnSecrets(t *testing.T) {
	t.Setenv("HMAC_KEY", "guard-test-key")
	svc, db, mail := deliverFixture(t)
	key := "pair-" + uuid.NewString()[:8]
	email, web := `<p>Pair with {{pairing}}</p>`, `Pairing sent`
	if err := db.Exec(`INSERT INTO "NotificationTemplates" ("id","group","key","email","web") VALUES (?,?,?,?,?)`,
		uuid.NewString(), "deliver-test", key, email, web).Error; err != nil {
		t.Fatal(err)
	}
	p := map[string]any{
		"reference": "PAIR-" + uuid.NewString(), "key": key, "userId": uuid.NewString(), "subject": "Pair",
		"channels": []string{"web", "email"}, "secret": []string{"pairing"},
		"data": map[string]any{"owner": "ada@example.test", "pairing": "XK7-" + theCode},
	}
	if err := svc.Deliver(p); err != nil {
		t.Fatal(err)
	}
	if sent := mail.sent(); len(sent) != 1 || !strings.Contains(sent[0], "XK7-"+theCode) {
		t.Fatalf("%q", sent)
	}
	if lk := leaks(t, db); len(lk) > 0 {
		t.Fatalf("a marked field was stored: %v", lk)
	}
}

func TestSecrets_TheMigrationScrubsOldRows(t *testing.T) {
	_, db, _ := deliverFixture(t)
	ref := "OLD-" + uuid.NewString()
	data, _ := json.Marshal(verificationPayload("old")["data"])
	// rows as they were written before D-130, straight into the tables
	if err := db.Exec(`INSERT INTO "NotificationLogs" ("id","reference","key","subject","channels","data","message","status")
		VALUES (?,?,?,?,'["email"]',CAST(? AS jsonb),'[{"channel":"email","status":true}]','success')`,
		uuid.NewString(), ref, "old", "Email Verification", string(data)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO "NotificationMessages" ("id","reference","user_id","key","subject","channel","data","message")
		VALUES (?,?,?,?,?,'web',CAST(? AS jsonb),CAST(? AS jsonb))`,
		uuid.NewString(), ref, "u-old", "old", "Email Verification", string(data), `"Code `+theCode+` sent"`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS "QueueJobs" ("id" uuid PRIMARY KEY, "name" varchar(255), "data" jsonb)`).Error; err != nil {
		t.Fatal(err)
	}
	job := map[string]any{"key": "old", "reference": ref, "log": map[string]any{"reference": ref, "channels": []string{"email"}, "data": json.RawMessage(data)}}
	jb, _ := json.Marshal(job)
	if err := db.Exec(`INSERT INTO "QueueJobs" ("id","name","data") VALUES (?,'message',CAST(? AS jsonb))`, uuid.NewString(), string(jb)).Error; err != nil {
		t.Fatal(err)
	}
	if lk := leaks(t, db); len(lk) == 0 {
		t.Fatal("the fixture stored nothing to scrub")
	}
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	for i := 0; i < 2; i++ { // and again: it can run twice
		if err := (&migrations.ScrubNotificationSecrets{}).Run(q); err != nil {
			t.Fatalf("scrub: %v", err)
		}
	}
	if lk := leaks(t, db); len(lk) > 0 {
		t.Fatalf("after the migration: %v", lk)
	}
	var owner string
	db.Raw(`SELECT "data"->>'owner' FROM "NotificationLogs" WHERE "reference" = ?`, ref).Scan(&owner)
	if owner != "ada@example.test" {
		t.Fatalf("the recipient went too: %q", owner)
	}
	var jobRef string
	db.Raw(`SELECT "data"->>'reference' FROM "QueueJobs" WHERE "data"->>'reference' = ?`, ref).Scan(&jobRef)
	if jobRef != ref {
		t.Fatal("the job lost its reference")
	}
}

type recordingPusher struct{ logs []*notificationlog.Log }

func (r *recordingPusher) PushLog(_, _ string, l *notificationlog.Log, _, _ int) error {
	r.logs = append(r.logs, l)
	return nil
}
