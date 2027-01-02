package migrations

import "github.com/awesome-goose/goose/modules/sql"

// IdentityScopedRoles lets a role be held over one unit (a team and everything beneath it) as
// well as over the whole workspace, gives a role a stable key, and lets a host decide the unit
// kinds and whether a name need only be unique beneath its parent (org.SetRules). Existing rows
// keep their meaning: every assignment is workspace-wide and every name unique in its workspace.
type IdentityScopedRoles struct{ sql.BaseMigration }

func (m *IdentityScopedRoles) Run(q *sql.Query) error {
	for _, s := range []string{
		`ALTER TABLE "IdentityRoleAssignments" ADD COLUMN IF NOT EXISTS "scope_unit_id" varchar(36) NOT NULL DEFAULT ''`,
		`ALTER TABLE "IdentityRoleAssignments" DROP CONSTRAINT IF EXISTS "IdentityRoleAssignments_pkey"`,
		`ALTER TABLE "IdentityRoleAssignments" ADD CONSTRAINT "IdentityRoleAssignments_pkey" PRIMARY KEY ("role_id", "subject_type", "subject_id", "scope_unit_id")`,
		`CREATE INDEX IF NOT EXISTS "idx_identity_role_assignments_unit" ON "IdentityRoleAssignments" ("workspace_id", "scope_unit_id") WHERE "scope_unit_id" <> ''`,
		`ALTER TABLE "IdentityCustomRoles" ADD COLUMN IF NOT EXISTS "key" varchar(40)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "uq_identity_custom_roles_key" ON "IdentityCustomRoles" ("workspace_id", "key") WHERE "key" IS NOT NULL`,
		`ALTER TABLE "IdentityTeams" DROP CONSTRAINT IF EXISTS "IdentityTeams_kind_check"`,
		`ALTER TABLE "IdentityTeams" ALTER COLUMN "kind" TYPE varchar(40)`,
		`ALTER TABLE "IdentityTeams" ADD COLUMN IF NOT EXISTS "name_scope" varchar(36) NOT NULL DEFAULT ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "uq_identity_teams_name_scope" ON "IdentityTeams" ("workspace_id", "name_scope", lower("name"))`,
		`DROP INDEX IF EXISTS "idx_identity_teams_name"`,
	} {
		if _, err := q.Exec(s); err != nil {
			return err
		}
	}
	return nil
}
