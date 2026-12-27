package migrations

import "github.com/awesome-goose/goose/modules/sql"

// RefreshTokenRotation adds, for refresh tokens (IdentityTokens type refresh):
// family (every token rotated from one sign-in shares it), used_at (set when
// it is exchanged: presenting it again ends the family) and last_used_at (idle
// expiry). Additive; only read with IDENTITY_REFRESH_ROTATION on.
type RefreshTokenRotation struct{ sql.BaseMigration }

func (m *RefreshTokenRotation) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`ALTER TABLE "IdentityTokens" ADD COLUMN IF NOT EXISTS "family" varchar(36) DEFAULT NULL`,
		`ALTER TABLE "IdentityTokens" ADD COLUMN IF NOT EXISTS "used_at" timestamptz DEFAULT NULL`,
		`ALTER TABLE "IdentityTokens" ADD COLUMN IF NOT EXISTS "last_used_at" timestamptz DEFAULT NULL`,
		`CREATE INDEX IF NOT EXISTS "IdentityTokens_family" ON "IdentityTokens" ("family") WHERE "family" IS NOT NULL`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
