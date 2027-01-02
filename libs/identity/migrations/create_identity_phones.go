package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityPhones holds the phone numbers people have proven to be theirs
// (pkg/phone): one account per number, one number per account. Additive.
type CreateIdentityPhones struct{ sql.BaseMigration }

func (m *CreateIdentityPhones) Run(q *sql.Query) error {
	_, err := q.Exec(`CREATE TABLE IF NOT EXISTS "IdentityPhones" (
		"phone"       varchar(16) NOT NULL PRIMARY KEY,
		"user_id"     varchar(36) NOT NULL UNIQUE,
		"verified_at" timestamptz NOT NULL
	)`)
	return err
}
