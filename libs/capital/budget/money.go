// Package budget is capital's pricing and billing engine (Origine D-327–D-332, "Budgets").
//
// A product publishes a Catalog: priced items, each with a unit kind and a halt behaviour, and
// a ladder of Bands. A workspace subscribes to a band; internally the band is a monthly budget
// (an Account) that reservations and usage draw down. A Subscription carries the workspace
// through its trial, renewals, grace, halt and deletion.
//
// The package holds the rules only: no database and no HTTP. It returns Events for the host to
// store and publish, and the host persists Accounts and Subscriptions.
//
// Money is in micro-units of the currency (1 USD = 1_000_000) and quantities in micro-units of
// the item's unit (1 hour = 1_000_000), both int64: sub-cent prices such as $0.00039 a minute
// and fractional hours stay exact.
package budget

import (
	"math/bits"
	"time"
)

// Micro is one unit in micro-units: Micro dollars is $1, Micro hours is one hour.
const Micro int64 = 1_000_000

// Dollars turns a whole amount into micro-units (Dollars(25) is $25).
func Dollars(n float64) int64 { return int64(n*float64(Micro) + 0.5) }

// Units turns a quantity into micro-units (Units(1.5) is one and a half units).
func Units(n float64) int64 { return int64(n*float64(Micro) + 0.5) }

// mulDiv is a*b/c rounded half up, without overflowing for any int64 a, b ≥ 0 and c > 0 whose
// result fits in an int64.
func mulDiv(a, b, c int64) int64 {
	if a <= 0 || b <= 0 || c <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	lo, carry := bits.Add64(lo, uint64(c)/2, 0)
	hi += carry
	if hi >= uint64(c) { // the result would overflow
		return int64(^uint64(0) >> 1)
	}
	q, _ := bits.Div64(hi, lo, uint64(c))
	if q > uint64(^uint64(0)>>1) {
		return int64(^uint64(0) >> 1)
	}
	return int64(q)
}

// Cost is price (micro-units of money per unit) times qty (micro-units of the unit).
func Cost(price, qty int64) int64 { return mulDiv(price, qty, Micro) }

// PeriodStart is the start of the calendar month (UTC) t falls in (BG-12).
func PeriodStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// PeriodEnd is when the month t falls in ends, which is when the next one starts.
func PeriodEnd(t time.Time) time.Time { return PeriodStart(t).AddDate(0, 1, 0) }

// Period names the month t falls in: "2026-12".
func Period(t time.Time) string { return PeriodStart(t).Format("2006-01") }

// Prorate is amount times the share of t's month that is left after t (BG-13: an upgrade
// charges the difference for the rest of the month; a trial converted mid-month pays the rest).
func Prorate(amount int64, t time.Time) int64 {
	start, end := PeriodStart(t), PeriodEnd(t)
	left := end.Sub(t.UTC())
	if left <= 0 {
		return 0
	}
	return mulDiv(amount, int64(left), int64(end.Sub(start)))
}

// HoursInPeriod is how many hours t's month has.
func HoursInPeriod(t time.Time) float64 { return PeriodEnd(t).Sub(PeriodStart(t)).Hours() }
