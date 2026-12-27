package migrations

import "github.com/awesome-goose/goose/modules/sql"

// UserPurgeAt adds IdentityUsers.purge_at: when a closed account may be erased
// (pkg/deletion). Additive; NULL for every account until it is closed.
type UserPurgeAt struct{ sql.BaseMigration }

func (m *UserPurgeAt) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`ALTER TABLE "IdentityUsers" ADD COLUMN IF NOT EXISTS "purge_at" timestamptz DEFAULT NULL`,
		`CREATE INDEX IF NOT EXISTS "IdentityUsers_purge_at" ON "IdentityUsers" ("purge_at") WHERE "purge_at" IS NOT NULL`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
