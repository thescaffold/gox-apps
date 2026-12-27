package migrations

import "github.com/awesome-goose/goose/modules/sql"

// CreateIdentityAbuseControl adds what rate limits and lockouts keep
// (pkg/abuse). Additive; the tables stay empty unless IDENTITY_ABUSE_CONTROL
// is on.
//
// IdentityRateCounters: fixed-window counters, one row per key (an address and
// an action). A window that has passed starts over on the next hit.
//
// IdentityLockouts: failed passwords per sign-in name (keyed by the name typed,
// so an unknown name locks the same way). From the fifth failure each one locks
// for twice as long as the last, up to an hour; a success clears it, and a
// quiet day forgives it.
type CreateIdentityAbuseControl struct{ sql.BaseMigration }

func (m *CreateIdentityAbuseControl) Run(q *sql.Query) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS "IdentityRateCounters" (
			"key"          varchar(300) NOT NULL PRIMARY KEY,
			"count"        integer      NOT NULL,
			"window_start" timestamptz  NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS "IdentityLockouts" (
			"key"             varchar(300) NOT NULL PRIMARY KEY,
			"failures"        integer      NOT NULL DEFAULT 0,
			"locked_until"    timestamptz  DEFAULT NULL,
			"last_failure_at" timestamptz  NOT NULL
		)`,
	} {
		if _, err := q.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
