package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityHandoffs holds sign-ins on their way from one address of a workspace to another
// (app/auth/handoff.go), for minutes at most, and names the session a handed-over one came from
// ("handed_from", "" for none): it lives no longer than that one. Additive.
type CreateIdentityHandoffs struct{ sql.BaseMigration }

func (m *CreateIdentityHandoffs) Run(q *sql.Query) error {
	for _, s := range []string{
		`CREATE TABLE IF NOT EXISTS "IdentityHandoffs" (
			"id"           varchar(64)  NOT NULL PRIMARY KEY,
			"workspace_id" varchar(36)  NOT NULL,
			"origin"       varchar(300) NOT NULL,
			"client_id"    varchar(255) NOT NULL,
			"challenge"    varchar(64)  NOT NULL,
			"user_id"      varchar(36)  NOT NULL DEFAULT '',
			"session_id"   varchar(36)  NOT NULL DEFAULT '',
			"code_hash"    varchar(64)  UNIQUE,
			"expires_at"   timestamptz  NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS "idx_identity_handoffs_expires_at" ON "IdentityHandoffs" ("expires_at")`,
		`ALTER TABLE "IdentityDeviceSessions" ADD COLUMN IF NOT EXISTS "handed_from" varchar(36) NOT NULL DEFAULT ''`,
	} {
		if _, err := q.Exec(s); err != nil {
			return err
		}
	}
	return nil
}
