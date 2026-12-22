package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityLegalAcceptances records who accepted which legal document and
// version (pkg/legal): a person at sign-up or later, a workspace when a host
// records it. Rows are evidence: an account's purge keeps them (they name only
// its id). Additive.
type CreateIdentityLegalAcceptances struct{ sql.BaseMigration }

func (m *CreateIdentityLegalAcceptances) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS "IdentityLegalAcceptances" (
			"id"           varchar(36)  NOT NULL PRIMARY KEY,
			"subject_type" varchar(16)  NOT NULL,
			"subject_id"   varchar(36)  NOT NULL,
			"document"     varchar(64)  NOT NULL,
			"version"      varchar(32)  NOT NULL,
			"accepted_at"  timestamptz  NOT NULL,
			"accepted_by"  varchar(36)  NOT NULL DEFAULT '',
			"context"      varchar(32)  NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "IdentityLegalAcceptances_once"
			ON "IdentityLegalAcceptances" ("subject_type", "subject_id", "document", "version")`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
