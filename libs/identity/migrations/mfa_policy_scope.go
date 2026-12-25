package migrations

import "github.com/awesome-goose/goose/modules/sql"

// MfaPolicyScope says whom a workspace's two-factor requirement covers (pkg/mfa): everyone, as
// before, or its owners and admins only.
type MfaPolicyScope struct{ sql.BaseMigration }

func (m *MfaPolicyScope) Run(q *sql.Query) error {
	_, err := q.Exec(`ALTER TABLE "IdentityMfaPolicies" ADD COLUMN IF NOT EXISTS "scope" varchar(16) NOT NULL DEFAULT 'all'`)
	return err
}
