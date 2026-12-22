package budget

import "time"

// Staff overrides and a trial's grace (Origine D-422, 0.4.7 O3 and O19).
//
// An Override is a staff raise of an account's limit: while it is in force the budget is never
// below Amount, whatever re-prices the account (a trial's band change, an upgrade, a renewal,
// a card), and a budget halted below it runs again. Before, staff edited Amount by hand, and the
// next re-pricing put the computed amount back (Penicent's raise fell to the trial cap when a
// new database moved its band).
//
// A trial's grace: a trial that reaches its budget keeps what runs for GraceHours (the
// catalogue's TrialGraceHours) before it halts, and its owners hear of it at the start
// (EvTrialGrace). New reservations are still refused at the limit (Check).

// Override is a staff raise of an account's limit.
type Override struct {
	// Amount is the least the budget is while the override is in force.
	Amount int64 `json:"amount"`
	// Until is when it ends; zero lasts until staff clear it.
	Until time.Time `json:"until,omitempty"`
	// Reason and By say why and who (staff), At when.
	Reason string    `json:"reason"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	// Base is what the budget would be without it, kept up to date by every re-pricing, so the
	// override's end puts it back.
	Base int64 `json:"base"`
}

const (
	// EvOverride: staff set or changed an override; Data "amount", "until", "reason", "by".
	EvOverride = "budget.override.set"
	// EvOverrideEnded: an override ended (its Until passed, or staff cleared it); Data "by"
	// when cleared.
	EvOverrideEnded = "budget.override.ended"
	// EvTrialGrace: a trial reached its budget and halts at Data "graceUntil" unless it gets
	// room (a card, a bigger band, an override).
	EvTrialGrace = "budget.trial.grace"
)

// inForce says whether o applies at now.
func (o *Override) inForce(now time.Time) bool {
	return o != nil && (o.Until.IsZero() || now.Before(o.Until))
}

// Base is the budget without a staff override.
func (a *Account) Base() int64 {
	if a.Override != nil {
		return a.Override.Base
	}
	return a.Amount
}

// Reprice sets the budget to computed, or to the override's amount when that is larger.
func (a *Account) Reprice(computed int64) {
	if a.Override != nil {
		a.Override.Base = computed
		a.Amount = max(computed, a.Override.Amount)
		return
	}
	a.Amount = computed
}

// carryOverride gives next (a renewal or a conversion of a) a's override while it is in force
// at now, and reprices next with it.
func (a *Account) carryOverride(next *Account, now time.Time) {
	if a.Override.inForce(now) {
		o := *a.Override
		next.Override = &o
		next.Reprice(next.Amount)
	}
}

// afterRaise forgets thresholds no longer crossed and resumes a budget halted below its new
// amount, as an upgrade does.
func (a *Account) afterRaise(reason string, now time.Time) []Event {
	for th := range a.Crossed {
		if a.Spent() < mulDiv(a.Amount, int64(th), 10_000) {
			delete(a.Crossed, th)
		}
	}
	a.Forecasted = false
	var out []Event
	if a.Halted && a.Spent() < a.Amount {
		a.Halted, a.HaltReason, a.Absorbed = false, "", 0
		out = append(out, a.event(EvResumed, now, map[string]any{"reason": reason}))
	}
	return out
}

// SetOverride sets o (nil clears the one in force). The budget becomes the larger of o.Amount
// and what it would be without it; a budget halted below that runs again.
func (a *Account) SetOverride(o *Override, by string, now time.Time) []Event {
	if o == nil {
		if a.Override == nil {
			return nil
		}
		base := a.Override.Base
		a.Override = nil
		a.Amount = base
		return append([]Event{a.event(EvOverrideEnded, now, map[string]any{"by": by})}, a.evaluate(now)...)
	}
	n := *o
	n.Base, n.At = a.Base(), now.UTC()
	if n.By == "" {
		n.By = by
	}
	a.Override = &n
	a.Reprice(n.Base)
	data := map[string]any{"amount": n.Amount, "reason": n.Reason, "by": n.By}
	if !n.Until.IsZero() {
		data["until"] = n.Until.UTC().Format(time.RFC3339)
	}
	out := []Event{a.event(EvOverride, now, a.amounts(data))}
	out = append(out, a.afterRaise("override", now)...)
	return append(out, a.evaluate(now)...)
}

// expireOverride ends an override whose Until has passed.
func (a *Account) expireOverride(now time.Time) []Event {
	if a.Override == nil || a.Override.inForce(now) {
		return nil
	}
	a.Amount = a.Override.Base
	a.Override = nil
	return []Event{a.event(EvOverrideEnded, now, nil)}
}

// inGrace says whether a trial at its budget keeps running at now: it starts the grace the
// first time (the event to send) and is true until it ends.
func (a *Account) inGrace(now time.Time) (bool, []Event) {
	if !a.Trial || a.GraceHours <= 0 || a.Halted {
		return false, nil
	}
	if a.GraceUntil == nil {
		until := now.Add(time.Duration(a.GraceHours) * time.Hour).UTC()
		a.GraceUntil = &until
		return true, []Event{a.event(EvTrialGrace, now, a.amounts(map[string]any{"graceUntil": until.Format(time.RFC3339), "spent": a.Spent()}))}
	}
	return now.Before(*a.GraceUntil), nil
}
