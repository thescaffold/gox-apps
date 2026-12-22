// Package abuse holds identity's rate limits and lockout back-off. Both live in
// the database, so every instance of the host sees the same counts and a
// restart forgets nothing.
//
// A Limit caps how often a key (an address and an action, or a person and a
// channel) may do something in a fixed window. A lockout counts failures for
// one person: the fifth locks for a minute, each further one for twice as long
// as the last, up to an hour. A success clears it; a day without failures
// forgives it.
//
// Identity applies them only when IDENTITY_ABUSE_CONTROL=true (Enabled): a
// host that turns them on gets 429s with Retry-After where it got none before.
package abuse

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

// EnabledEnv turns identity's limits and lockouts on.
const EnabledEnv = "IDENTITY_ABUSE_CONTROL"

// Enabled reports whether IDENTITY_ABUSE_CONTROL is true.
func Enabled() bool { return strings.EqualFold(strings.TrimSpace(os.Getenv(EnabledEnv)), "true") }

// Limit is one rule: at most Max hits per Window.
type Limit struct {
	Max    int
	Window time.Duration
	// PerAddress marks a limit keyed by client address; IPFactorEnv scales it.
	PerAddress bool
}

// IPFactorEnv multiplies every per-address limit. Behind no proxy, or in a
// test run, every caller shares one address; a factor above 1 keeps the
// limits from tripping there. It is never below 1.
const IPFactorEnv = "IDENTITY_IP_LIMIT_FACTOR"

func (l Limit) max() int {
	if !l.PerAddress {
		return l.Max
	}
	f, err := strconv.Atoi(os.Getenv(IPFactorEnv))
	if err != nil || f < 1 {
		f = 1
	}
	if l.Max > math.MaxInt32/f {
		return math.MaxInt32
	}
	return l.Max * f
}

// Lockout tuning.
const (
	// FreeFailures is how many failures pass before the first lock.
	FreeFailures = 4
	firstLock    = time.Minute
	maxLock      = time.Hour
	forgiveAfter = 24 * time.Hour
)

// Store keeps counters and lockouts.
type Store struct {
	DB  *gorm.DB
	Now func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Hit counts one use of key under l. It reports whether the use is allowed
// and, when it is not, how long until the window ends.
func (s *Store) Hit(ctx context.Context, key string, l Limit) (bool, time.Duration, error) {
	now := s.now()
	var row struct {
		Count       int
		WindowStart time.Time
	}
	err := s.DB.WithContext(ctx).Raw(`INSERT INTO "IdentityRateCounters" ("key", "count", "window_start") VALUES (?, 1, ?)
		ON CONFLICT ("key") DO UPDATE SET
			"count" = CASE WHEN "IdentityRateCounters"."window_start" <= ? THEN 1 ELSE "IdentityRateCounters"."count" + 1 END,
			"window_start" = CASE WHEN "IdentityRateCounters"."window_start" <= ? THEN EXCLUDED."window_start" ELSE "IdentityRateCounters"."window_start" END
		RETURNING "count", "window_start"`, key, now, now.Add(-l.Window), now.Add(-l.Window)).Scan(&row).Error
	if err != nil {
		return false, 0, err
	}
	if row.Count > l.max() {
		return false, row.WindowStart.Add(l.Window).Sub(now), nil
	}
	return true, 0, nil
}

// Locked reports how long key stays locked; zero when it is not.
func (s *Store) Locked(ctx context.Context, key string) (time.Duration, error) {
	var row struct{ LockedUntil *time.Time }
	err := s.DB.WithContext(ctx).Raw(`SELECT "locked_until" FROM "IdentityLockouts" WHERE "key" = ?`, key).Scan(&row).Error
	if err != nil || row.LockedUntil == nil {
		return 0, err
	}
	if d := row.LockedUntil.Sub(s.now()); d > 0 {
		return d, nil
	}
	return 0, nil
}

// lockFor is the lock after the nth failure.
func lockFor(n int) time.Duration {
	if n <= FreeFailures {
		return 0
	}
	d := firstLock
	for i := FreeFailures + 1; i < n && d < maxLock; i++ {
		d *= 2
	}
	return min(d, maxLock)
}

// Fail records a failure for key and returns the lock it now carries (zero
// while failures are still free).
func (s *Store) Fail(ctx context.Context, key string) (time.Duration, error) {
	now := s.now()
	var n int
	err := s.DB.WithContext(ctx).Raw(`INSERT INTO "IdentityLockouts" ("key", "failures", "last_failure_at") VALUES (?, 1, ?)
		ON CONFLICT ("key") DO UPDATE SET
			"failures" = CASE WHEN "IdentityLockouts"."last_failure_at" <= ? THEN 1 ELSE "IdentityLockouts"."failures" + 1 END,
			"last_failure_at" = EXCLUDED."last_failure_at"
		RETURNING "failures"`, key, now, now.Add(-forgiveAfter)).Scan(&n).Error
	if err != nil {
		return 0, err
	}
	d := lockFor(n)
	if d > 0 {
		err = s.DB.WithContext(ctx).Exec(`UPDATE "IdentityLockouts" SET "locked_until" = ? WHERE "key" = ?`, now.Add(d), key).Error
	}
	return d, err
}

// Clear forgets key's failures (after a success).
func (s *Store) Clear(ctx context.Context, key string) error {
	return s.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityLockouts" WHERE "key" = ?`, key).Error
}

// Wait words a duration for a person: "30 seconds", "2 minutes", "1 hour".
func Wait(d time.Duration) string {
	switch {
	case d <= 0:
		return "a moment"
	case d < time.Minute:
		s := int(math.Ceil(d.Seconds()))
		return plural(s, "second")
	case d < time.Hour:
		return plural(int(math.Ceil(d.Minutes())), "minute")
	}
	return plural(int(math.Ceil(d.Hours())), "hour")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// RetryAfter is the Retry-After header value for d, in whole seconds.
func RetryAfter(d time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(d.Seconds()))))
}
