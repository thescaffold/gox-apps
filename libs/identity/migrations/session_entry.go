package migrations

import "github.com/awesome-goose/goose/modules/sql"

// SessionEntry records which workspace a device session is for (pkg/entry): the only one it
// opens (bound_workspace_id, "" for any), and the one whose single sign-on made it
// (sso_workspace_id) with the connection's settings at the time (sso_proof). A sign-in waiting for its second factor carries both (carry).
type SessionEntry struct{ sql.BaseMigration }

func (m *SessionEntry) Run(q *sql.Query) error {
	for _, s := range []string{
		`ALTER TABLE "IdentityDeviceSessions" ADD COLUMN IF NOT EXISTS "bound_workspace_id" varchar(36) NOT NULL DEFAULT ''`,
		`ALTER TABLE "IdentityDeviceSessions" ADD COLUMN IF NOT EXISTS "sso_workspace_id" varchar(36) NOT NULL DEFAULT ''`,
		`ALTER TABLE "IdentityDeviceSessions" ADD COLUMN IF NOT EXISTS "sso_proof" varchar(64) NOT NULL DEFAULT ''`,
		`ALTER TABLE "IdentityMfaChallenges" ADD COLUMN IF NOT EXISTS "carry" text NOT NULL DEFAULT ''`,
	} {
		if _, err := q.Exec(s); err != nil {
			return err
		}
	}
	return nil
}
