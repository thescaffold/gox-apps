package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityUsernames holds the accounts that sign in with a username and PIN at their
// workspace's address (pkg/username), and the browsers and networks they signed in from, which its
// limits need. Additive; empty unless the host turns usernames on.
type CreateIdentityUsernames struct{ sql.BaseMigration }

func (m *CreateIdentityUsernames) Run(q *sql.Query) error {
	return run(q,
		`CREATE TABLE IF NOT EXISTS "IdentityUsernames" (
			"user_id"         varchar(36) NOT NULL PRIMARY KEY,
			"workspace_id"    varchar(36) NOT NULL,
			"username"        varchar(40) NOT NULL,
			"pin_hash"        text        NOT NULL DEFAULT '',
			"pin_given"       boolean     NOT NULL DEFAULT false,
			"pin_expires_at"  timestamptz DEFAULT NULL,
			"last_sign_in_at" timestamptz DEFAULT NULL,
			"created_by"      varchar(36) NOT NULL DEFAULT '',
			"created_at"      timestamptz NOT NULL,
			"updated_at"      timestamptz NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "IdentityUsernames_workspace_username" ON "IdentityUsernames" ("workspace_id", "username")`,
		`CREATE TABLE IF NOT EXISTS "IdentityUsernamePlaces" (
			"workspace_id" varchar(36)  NOT NULL,
			"place"        varchar(200) NOT NULL,
			"seen_at"      timestamptz  NOT NULL,
			PRIMARY KEY ("workspace_id", "place")
		)`,
		`CREATE INDEX IF NOT EXISTS "IdentityUsernamePlaces_seen" ON "IdentityUsernamePlaces" ("seen_at")`,
	)
}

// UsersWithoutEmail lets more than one account have no email address (''): an address stays one
// account's. It replaces the index of a database made before; a new one has it already.
type UsersWithoutEmail struct{ sql.BaseMigration }

func (m *UsersWithoutEmail) Run(q *sql.Query) error {
	return run(q, `DO $$ BEGIN
		IF EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('"idx_identity_users_email"') AND indpred IS NULL) THEN
			DROP INDEX "idx_identity_users_email";
			CREATE UNIQUE INDEX "idx_identity_users_email" ON "IdentityUsers" ("email") WHERE "email" <> '';
		END IF;
	END $$`)
}

func run(q *sql.Query, stmts ...string) error {
	for _, s := range stmts {
		if _, err := q.Exec(s); err != nil {
			return err
		}
	}
	return nil
}
