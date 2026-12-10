package migrations

import "github.com/awesome-goose/goose/modules/sql"

// AddCapitalBudgetCardChecks makes the table of budget card checks (app/budgets: POST
// /budget/card/start and /confirm): one row per check a workspace opened, so a check is confirmed
// only by the workspace that opened it, with the amount it took (a Paystack check) and whether
// that was given back.
type AddCapitalBudgetCardChecks struct{ sql.BaseMigration }

func (m *AddCapitalBudgetCardChecks) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetCardChecks" (
			"reference"    varchar(255) PRIMARY KEY,
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"user_id"      varchar(64)  NOT NULL DEFAULT '',
			"provider"     varchar(32)  NOT NULL,
			"currency"     varchar(8)   NOT NULL,
			"amount"       bigint       NOT NULL DEFAULT 0,
			"customer"     varchar(255) NOT NULL DEFAULT '',
			"state"        varchar(16)  NOT NULL,
			"message"      text         NOT NULL DEFAULT '',
			"created_at"   timestamptz  NOT NULL DEFAULT now(),
			"updated_at"   timestamptz  NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_card_checks_refunds" ON "CapitalBudgetCardChecks" ("updated_at") WHERE "state" = 'refund_pending'`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (m *AddCapitalBudgetCardChecks) Rollback(q *sql.Query) error {
	_, err := q.Exec(`DROP TABLE IF EXISTS "CapitalBudgetCardChecks"`)
	return err
}
