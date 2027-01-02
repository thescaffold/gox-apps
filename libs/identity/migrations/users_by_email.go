package migrations

import "github.com/awesome-goose/goose/modules/sql"

// UsersByEmail indexes accounts by address as they are looked up, whatever its case: an invitation
// asks whether an address is a member's or has an account. Without it each answer reads every account.
type UsersByEmail struct{ sql.BaseMigration }

func (m *UsersByEmail) Run(q *sql.Query) error {
	_, err := q.Exec(`CREATE INDEX IF NOT EXISTS "IdentityUsers_lower_email" ON "IdentityUsers" (lower("email"))`)
	return err
}
