package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityMfaResets remembers whose second factor was reset (mfa.Reset), until they set up a
// new one.
type CreateIdentityMfaResets struct{ sql.BaseMigration }

func (m *CreateIdentityMfaResets) Run(q *sql.Query) error {
	_, err := q.Exec(`CREATE TABLE IF NOT EXISTS "IdentityMfaResets" (
		"user_id"  varchar(36) PRIMARY KEY,
		"reset_at" timestamptz NOT NULL
	)`)
	return err
}
