package migrations

import (
	"encoding/json"
	"fmt"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/notification/pkg/secrets"
)

// AddSealedToNotificationLogs gives each log the column that holds, encrypted,
// the data its message is sent with until it is delivered (D-130). Additive
// and idempotent.
type AddSealedToNotificationLogs struct{ sql.BaseMigration }

func (m *AddSealedToNotificationLogs) Run(q *sql.Query) error {
	_, err := q.Exec(`ALTER TABLE "NotificationLogs" ADD COLUMN IF NOT EXISTS "sealed" text DEFAULT NULL`)
	return err
}

// ScrubNotificationSecrets takes the one-time codes, tokens and the links that
// carry them out of the rows written before notification redacted them
// (D-130): the logs' and in-app messages' data, the text rendered from it,
// and the copies of whole logs that queued jobs used to carry. It can run
// again; a scrubbed row is left as it is.
type ScrubNotificationSecrets struct{ sql.BaseMigration }

const scrubBatch = 500

func (m *ScrubNotificationSecrets) Run(q *sql.Query) error {
	for _, table := range []string{"NotificationLogs", "NotificationMessages"} {
		if err := scrubTable(q, table); err != nil {
			return err
		}
	}
	// queued jobs held the whole log; the worker needs only its reference
	rows, err := q.Raw(`SELECT to_regclass('"QueueJobs"') IS NOT NULL AS "present"`)
	if err != nil {
		return err
	}
	if len(rows) == 1 && rows[0]["present"] == true {
		if _, err := q.Exec(`UPDATE "QueueJobs" SET "data" = "data" - 'log'
			WHERE jsonb_typeof("data") = 'object' AND jsonb_exists("data", 'log') AND jsonb_exists("data", 'reference')
			AND jsonb_typeof("data"->'log') = 'object' AND jsonb_exists("data"->'log', 'channels')`); err != nil {
			return fmt.Errorf("scrub QueueJobs: %w", err)
		}
	}
	return nil
}

// scrubTable redacts the data of every row of a NotificationLogs-shaped table
// (id, data, message), and takes the secrets it held out of the message too.
func scrubTable(q *sql.Query, table string) error {
	last := ""
	for {
		rows, err := q.Raw(`SELECT "id", "data"::text AS "data", "message"::text AS "message" FROM "`+table+`"
			WHERE "id" > ? AND "data" IS NOT NULL ORDER BY "id" LIMIT ?`, last, scrubBatch)
		if err != nil {
			return fmt.Errorf("scrub %s: %w", table, err)
		}
		for _, r := range rows {
			id := str(r["id"])
			last = id
			data := json.RawMessage(str(r["data"]))
			red, changed := secrets.Redact(data, nil)
			if !changed {
				continue
			}
			msg := str(r["message"])
			var newMsg any // NULL stays NULL
			if r["message"] != nil {
				scrubbed := secrets.Scrub(msg, secrets.Values(data, nil))
				if !json.Valid([]byte(scrubbed)) {
					scrubbed = msg
				}
				newMsg = scrubbed
			}
			if _, err := q.Exec(`UPDATE "`+table+`" SET "data" = CAST(? AS jsonb), "message" = CAST(? AS jsonb) WHERE "id" = ?`,
				string(red), newMsg, id); err != nil {
				return fmt.Errorf("scrub %s %s: %w", table, id, err)
			}
		}
		if len(rows) < scrubBatch {
			return nil
		}
	}
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}
