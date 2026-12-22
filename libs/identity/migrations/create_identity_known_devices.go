package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityKnownDevices keeps the devices each person has signed in from,
// so the first sign-in from one they never used can be told to them
// (IDENTITY_NEW_DEVICE_NOTICE). Additive.
type CreateIdentityKnownDevices struct{ sql.BaseMigration }

func (m *CreateIdentityKnownDevices) Run(q *sql.Query) error {
	_, err := q.Exec(`CREATE TABLE IF NOT EXISTS "IdentityKnownDevices" (
		"user_id"       varchar(36) NOT NULL,
		"device_id"     varchar(36) NOT NULL,
		"first_seen_at" timestamptz NOT NULL,
		"last_seen_at"  timestamptz NOT NULL,
		PRIMARY KEY ("user_id", "device_id")
	)`)
	return err
}
