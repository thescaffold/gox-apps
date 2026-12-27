package migrations

import "github.com/awesome-goose/goose/modules/sql"

// AddCapitalBudgetWallets makes the tables of a workspace's wallet (budget/wallet): what it
// holds, every movement (its reference is unique, so a payment is credited and a charge taken
// once), and the payments opened to fund it. Amounts are micro-units.
type AddCapitalBudgetWallets struct{ sql.BaseMigration }

func (m *AddCapitalBudgetWallets) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetWallets" (
			"workspace_id" varchar(64) NOT NULL,
			"product"      varchar(64) NOT NULL,
			"currency"     varchar(8)  NOT NULL,
			"balance"      bigint      NOT NULL DEFAULT 0 CHECK ("balance" >= 0),
			"created_at"   timestamptz NOT NULL DEFAULT now(),
			"updated_at"   timestamptz NOT NULL DEFAULT now(),
			PRIMARY KEY ("workspace_id", "product")
		)`,
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetWalletEntries" (
			"id"           bigserial    PRIMARY KEY,
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"kind"         varchar(16)  NOT NULL,
			"amount"       bigint       NOT NULL,
			"balance"      bigint       NOT NULL,
			"currency"     varchar(8)   NOT NULL,
			"reference"    varchar(255) NOT NULL UNIQUE,
			"reason"       text         NOT NULL DEFAULT '',
			"by"           varchar(64)  NOT NULL DEFAULT '',
			"created_at"   timestamptz  NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_wallet_entries_ws" ON "CapitalBudgetWalletEntries" ("workspace_id", "product", "id")`,
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetWalletFundings" (
			"reference"    varchar(255) PRIMARY KEY,
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"user_id"      varchar(64)  NOT NULL DEFAULT '',
			"provider"     varchar(32)  NOT NULL,
			"currency"     varchar(8)   NOT NULL,
			"asked"        bigint       NOT NULL,
			"paid"         bigint       NOT NULL DEFAULT 0,
			"channel"      varchar(32)  NOT NULL DEFAULT '',
			"state"        varchar(16)  NOT NULL,
			"message"      text         NOT NULL DEFAULT '',
			"created_at"   timestamptz  NOT NULL DEFAULT now(),
			"updated_at"   timestamptz  NOT NULL DEFAULT now()
		)`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_wallet_fundings_open" ON "CapitalBudgetWalletFundings" ("updated_at") WHERE "state" IN ('open', 'pending')`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (m *AddCapitalBudgetWallets) Rollback(q *sql.Query) error {
	for _, t := range []string{"CapitalBudgetWalletFundings", "CapitalBudgetWalletEntries", "CapitalBudgetWallets"} {
		if _, err := q.Exec(`DROP TABLE IF EXISTS "` + t + `"`); err != nil {
			return err
		}
	}
	return nil
}
