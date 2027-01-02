package migrations

import "github.com/awesome-goose/goose/modules/sql"

// IdentityInvitationRoles lets an invitation carry roles besides its seat, each over the whole
// workspace or over one unit (pkg/invitation RoleGrant). Existing invitations carry none.
type IdentityInvitationRoles struct{ sql.BaseMigration }

func (m *IdentityInvitationRoles) Run(q *sql.Query) error {
	_, err := q.Exec(`ALTER TABLE "IdentityInvitations" ADD COLUMN IF NOT EXISTS "roles" jsonb NOT NULL DEFAULT '[]'::jsonb`)
	return err
}
