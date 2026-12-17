package migrations

import "github.com/awesome-goose/goose/modules/sql"

// DeviceSessionAuthMethod is how a device session's second sign-in step was passed and when
// (amr: "otp", "webauthn" or "recovery"; auth_time), so every token minted for the session
// carries them and a host can require a security key, and a recent one (Octopus FR-BO-1).
type DeviceSessionAuthMethod struct{ sql.BaseMigration }

func (m *DeviceSessionAuthMethod) Run(q *sql.Query) error {
	for _, s := range []string{
		`ALTER TABLE "IdentityDeviceSessions" ADD COLUMN IF NOT EXISTS "amr" varchar(64) NOT NULL DEFAULT ''`,
		`ALTER TABLE "IdentityDeviceSessions" ADD COLUMN IF NOT EXISTS "auth_time" timestamp DEFAULT NULL`,
	} {
		if _, err := q.Exec(s); err != nil {
			return err
		}
	}
	return nil
}
