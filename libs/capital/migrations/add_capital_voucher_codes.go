package migrations

import "github.com/awesome-goose/goose/modules/sql"

// AddCapitalVoucherCodes lets a workspace have voucher types of its own, the codes it gives its
// buyers (package voucher): percent or fixed, for some items, until a day, so many times, and who
// used each on what. Rows made before, and types without a workspace, are as they were.
type AddCapitalVoucherCodes struct{ sql.BaseMigration }

func (m *AddCapitalVoucherCodes) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`ALTER TABLE "CapitalVoucherTypes"
			ADD COLUMN IF NOT EXISTS "workspace_id" varchar(64) NOT NULL DEFAULT '',
			ADD COLUMN IF NOT EXISTS "kind"         varchar(16) NOT NULL DEFAULT 'fixed',
			ADD COLUMN IF NOT EXISTS "items"        jsonb       NOT NULL DEFAULT '[]',
			ADD COLUMN IF NOT EXISTS "uses"         integer     NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS "uses_each"    integer     NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS "starts_at"    timestamptz,
			ADD COLUMN IF NOT EXISTS "ends_at"      timestamptz,
			ADD COLUMN IF NOT EXISTS "off"          boolean     NOT NULL DEFAULT false`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "idx_capital_voucher_types_code" ON "CapitalVoucherTypes" ("workspace_id", lower("token"))
			WHERE "workspace_id" <> '' AND "deleted_at" IS NULL`,
		`ALTER TABLE "CapitalVouchers"
			ADD COLUMN IF NOT EXISTS "reference"  varchar(255),
			ADD COLUMN IF NOT EXISTS "item"       varchar(64) NOT NULL DEFAULT '',
			ADD COLUMN IF NOT EXISTS "value"      bigint      NOT NULL DEFAULT 0,
			ADD COLUMN IF NOT EXISTS "expires_at" timestamptz`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "idx_capital_vouchers_reference" ON "CapitalVouchers" ("workspace_id", "reference") WHERE "reference" IS NOT NULL`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (m *AddCapitalVoucherCodes) Rollback(q *sql.Query) error {
	for _, stmt := range []string{
		`DROP INDEX IF EXISTS "idx_capital_vouchers_reference"`,
		`DROP INDEX IF EXISTS "idx_capital_voucher_types_code"`,
		`ALTER TABLE "CapitalVouchers" DROP COLUMN IF EXISTS "reference", DROP COLUMN IF EXISTS "item", DROP COLUMN IF EXISTS "value", DROP COLUMN IF EXISTS "expires_at"`,
		`ALTER TABLE "CapitalVoucherTypes" DROP COLUMN IF EXISTS "workspace_id", DROP COLUMN IF EXISTS "kind", DROP COLUMN IF EXISTS "items", DROP COLUMN IF EXISTS "uses",
			DROP COLUMN IF EXISTS "uses_each", DROP COLUMN IF EXISTS "starts_at", DROP COLUMN IF EXISTS "ends_at", DROP COLUMN IF EXISTS "off"`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
