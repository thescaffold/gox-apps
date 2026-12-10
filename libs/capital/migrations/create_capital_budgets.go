package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateCapitalBudgets makes the budget engine's tables (budget/engine, Origine D-327–D-332):
// a subscription per workspace and product, an account per budget and month, the ledger of
// everything recorded (with idempotency keys), closed months, and events for the host.
type CreateCapitalBudgets struct{ sql.BaseMigration }

func (m *CreateCapitalBudgets) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetSubscriptions" (
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"state"        varchar(16)  NOT NULL,
			"band_key"     varchar(64)  NOT NULL,
			"data"         jsonb        NOT NULL,
			"created_at"   timestamptz  NOT NULL DEFAULT now(),
			"updated_at"   timestamptz  NOT NULL DEFAULT now(),
			PRIMARY KEY ("workspace_id", "product")
		)`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_subscriptions_state" ON "CapitalBudgetSubscriptions" ("state")`,
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetAccounts" (
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"budget"       varchar(64)  NOT NULL DEFAULT '',
			"period"       varchar(7)   NOT NULL,
			"band_key"     varchar(64)  NOT NULL,
			"amount"       bigint       NOT NULL,
			"spent"        bigint       NOT NULL,
			"halted"       boolean      NOT NULL DEFAULT false,
			"data"         jsonb        NOT NULL,
			"updated_at"   timestamptz  NOT NULL DEFAULT now(),
			PRIMARY KEY ("workspace_id", "product", "budget", "period")
		)`,
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetLedger" (
			"id"           bigserial    PRIMARY KEY,
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"budget"       varchar(64)  NOT NULL DEFAULT '',
			"period"       varchar(7)   NOT NULL,
			"op"           varchar(16)  NOT NULL,
			"sku"          varchar(64)  NOT NULL DEFAULT '',
			"entity"       varchar(128) NOT NULL DEFAULT '',
			"qty"          bigint       NOT NULL DEFAULT 0,
			"cost"         bigint       NOT NULL DEFAULT 0,
			"key"          varchar(255) DEFAULT NULL,
			"at"           timestamptz  NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "idx_capital_budget_ledger_key" ON "CapitalBudgetLedger" ("workspace_id", "product", "key") WHERE "key" IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_ledger_period" ON "CapitalBudgetLedger" ("workspace_id", "product", "period")`,
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetInvoices" (
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"budget"       varchar(64)  NOT NULL DEFAULT '',
			"period"       varchar(7)   NOT NULL,
			"due"          bigint       NOT NULL,
			"data"         jsonb        NOT NULL,
			"created_at"   timestamptz  NOT NULL DEFAULT now(),
			PRIMARY KEY ("workspace_id", "product", "budget", "period")
		)`,
		`CREATE TABLE IF NOT EXISTS "CapitalBudgetEvents" (
			"id"           bigserial    PRIMARY KEY,
			"type"         varchar(64)  NOT NULL,
			"workspace_id" varchar(64)  NOT NULL,
			"product"      varchar(64)  NOT NULL,
			"budget"       varchar(64)  NOT NULL DEFAULT '',
			"payload"      jsonb        NOT NULL,
			"at"           timestamptz  NOT NULL,
			"published_at" timestamptz  DEFAULT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS "idx_capital_budget_events_unpublished" ON "CapitalBudgetEvents" ("id") WHERE "published_at" IS NULL`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
