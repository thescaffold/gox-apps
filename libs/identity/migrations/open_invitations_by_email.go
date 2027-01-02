package migrations

import "github.com/awesome-goose/goose/modules/sql"

// OpenInvitationsByEmail indexes a workspace's open invitations by address: each new one closes any
// other to the same address, which without it reads every invitation the workspace ever sent.
type OpenInvitationsByEmail struct{ sql.BaseMigration }

func (m *OpenInvitationsByEmail) Run(q *sql.Query) error {
	_, err := q.Exec(`CREATE INDEX IF NOT EXISTS "idx_identity_invitations_open_email" ON "IdentityInvitations" ("workspace_id", "email")
		WHERE "kind" = 'email' AND "accepted_at" IS NULL AND "revoked_at" IS NULL`)
	return err
}
