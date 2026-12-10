package migrations

import "github.com/awesome-goose/goose/modules/sql"

// AddCapitalBudgetCharges makes the table budget/collect charges from: one row per
// budget.charge.due event (its key is unique), with the attempts, the next try and the outcome.
type AddCapitalBudgetCharges struct{ sql.BaseMigration }

func (m *AddCapitalBudgetCharges) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetCharges" (
			"id"           bigserial    PRIMARY KEY,
			"key"          varchar(255) NOT NULL UNIQUE,
			"reference"    varchar(64)  NOT NULL UNIQUE,
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"budget"       varchar(64)  NOT NULL DEFAULT '',
			"reason"       varchar(32)  NOT NULL,
			"band_key"     varchar(64)  NOT NULL DEFAULT '',
			"amount"       bigint       NOT NULL,
			"currency"     varchar(8)   NOT NULL,
			"state"        varchar(16)  NOT NULL,
			"attempts"     integer      NOT NULL DEFAULT 0,
			"declines"     integer      NOT NULL DEFAULT 0,
			"next_at"      timestamptz,
			"provider"     varchar(32)  NOT NULL DEFAULT '',
			"code"         varchar(64)  NOT NULL DEFAULT '',
			"message"      text         NOT NULL DEFAULT '',
			"created_at"   timestamptz  NOT NULL DEFAULT now(),
			"updated_at"   timestamptz  NOT NULL DEFAULT now(),
			"paid_at"      timestamptz
		)`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_charges_due" ON "CapitalBudgetCharges" ("next_at") WHERE "state" IN ('due', 'declined', 'pending')`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_charges_ws" ON "CapitalBudgetCharges" ("workspace_id", "product", "created_at")`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (m *AddCapitalBudgetCharges) Rollback(q *sql.Query) error {
	_, err := q.Exec(`DROP TABLE IF EXISTS "CapitalBudgetCharges"`)
	return err
}
