package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityExports records every data export a person asked for
// (pkg/export). The archive is built when the link is opened and never stored,
// so the row holds only the link's hash, when it expires, and who asked and
// downloaded, from where: the audit of exports. Additive.
type CreateIdentityExports struct{ sql.BaseMigration }

func (m *CreateIdentityExports) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS "IdentityExports" (
			"id"            varchar(36)  NOT NULL PRIMARY KEY,
			"user_id"       varchar(36)  NOT NULL,
			"token_hash"    varchar(64)  NOT NULL,
			"created_at"    timestamptz  NOT NULL,
			"created_ip"    varchar(64)  NOT NULL DEFAULT '',
			"expires_at"    timestamptz  NOT NULL,
			"downloaded_at" timestamptz  DEFAULT NULL,
			"downloaded_ip" varchar(64)  NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "IdentityExports_token" ON "IdentityExports" ("token_hash")`,
		`CREATE INDEX IF NOT EXISTS "IdentityExports_user" ON "IdentityExports" ("user_id", "created_at")`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
