package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityPowSpent keeps the proof-of-work challenges already used
// (pkg/pow), until they would have expired anyway. Additive; empty unless
// IDENTITY_POW_REQUIRED is on.
type CreateIdentityPowSpent struct{ sql.BaseMigration }

func (m *CreateIdentityPowSpent) Run(q *sql.Query) error {
	_, err := q.Exec(`CREATE TABLE IF NOT EXISTS "IdentityPowSpent" (
		"challenge_hash" varchar(64) NOT NULL PRIMARY KEY,
		"expires_at"     timestamptz NOT NULL
	)`)
	return err
}
