package budget

import (
	"errors"
	"fmt"
	"time"
)

// State is where a workspace's subscription is in its life (§5).
type State string

const (
	StateTrial   State = "trial"
	StateActive  State = "active"
	StateGrace   State = "grace"
	StateHalted  State = "halted" // the account is ending: nothing runs, data is kept
	StateDeleted State = "deleted"
	// StateCancelled: the host deleted the workspace and may still restore it (Origine keeps a
	// deleted organization 7 days). Nothing is charged, ticked or used: the collector voids its
	// charges. Reinstate takes it back to the state it was cancelled in.
	StateCancelled State = "cancelled"
)

// Causes of StateHalted.
const (
	CauseTrialEnded    = "trial_ended"    // no card on the trial's last day (BG-11)
	CausePaymentFailed = "payment_failed" // the renewal charge failed through the grace (BG-17)
)

// Lifecycle timings (BG-11, BG-17, BG-18).
const (
	TrialDays         = 14
	GraceDays         = 7
	TrialDeleteDays   = 14 // after a trial halts
	PaymentDeleteDays = 7  // after a failed payment halts
)

// TrialReminders are the days before a trial ends when the workspace is asked for a card.
var TrialReminders = []int{3, 1}

// DeleteNotices are the days before deletion when the workspace is warned (and at the halt).
var DeleteNotices = []int{3, 1}

const day = 24 * time.Hour

// Subscription is a workspace's place in the lifecycle for one product.
type Subscription struct {
	Workspace string `json:"workspace"`
	Product   string `json:"product"`
	BandKey   string `json:"bandKey"`
	// NextBandKey is a downgrade waiting for renewal (BG-13).
	NextBandKey string `json:"nextBandKey,omitempty"`
	State       State  `json:"state"`
	Card        bool   `json:"card"`
	// Addons are the add-on budgets turned on, by budget name, with their band key (BG-28).
	Addons map[string]string `json:"addons,omitempty"`
	// Seats is the most members the workspace may have: the seats it picked (Origine D-382,
	// Octopus BL-8). 0 is no limit: a product that sells no seats, or a workspace from before.
	Seats int `json:"seats,omitempty"`
	// NextSeats is a smaller seat count waiting for renewal, as NextBandKey is for a band.
	NextSeats int `json:"nextSeats,omitempty"`

	TrialEnds time.Time `json:"trialEnds,omitempty"`
	GraceEnds time.Time `json:"graceEnds,omitempty"`
	HaltedAt  time.Time `json:"haltedAt,omitempty"`
	DeleteAt  time.Time `json:"deleteAt,omitempty"`
	Cause     string    `json:"cause,omitempty"`
	// CancelledAt and CancelledFrom: when the host cancelled it, and the state Reinstate restores.
	CancelledAt   time.Time `json:"cancelledAt,omitempty"`
	CancelledFrom State     `json:"cancelledFrom,omitempty"`

	// Sent keeps the reminders and notices already sent, so each goes once.
	Sent map[string]bool `json:"sent,omitempty"`
}

// ErrState: the change doesn't apply in the subscription's state.
var ErrState = errors.New("budget: not possible in this state")

// StartTrial begins band's 14-day trial without a card. A free band needs no trial: it starts
// active.
func StartTrial(ws, product string, band Band, now time.Time) *Subscription {
	s := &Subscription{Workspace: ws, Product: product, BandKey: band.Key}
	if band.Amount == 0 {
		s.State = StateActive
		return s
	}
	s.State, s.TrialEnds = StateTrial, now.UTC().Add(TrialDays*day)
	return s
}

func (s *Subscription) event(typ string, now time.Time, data map[string]any) Event {
	return Event{Type: typ, Workspace: s.Workspace, Product: s.Product, At: now.UTC(), Data: data}
}

func (s *Subscription) once(key string) bool {
	if s.Sent[key] {
		return false
	}
	if s.Sent == nil {
		s.Sent = map[string]bool{}
	}
	s.Sent[key] = true
	return true
}

// AddCard records a card. A trial, or an account halted at its trial's end and not yet
// deleted, becomes active: the host charges the rest of the month (Prorate of the band) and
// opens the month's budget without the trial cap.
func (s *Subscription) AddCard(now time.Time) ([]Event, error) {
	s.Card = true
	return s.convert(now, "card"), nil
}

// AddFunds is AddCard for a wallet that holds the budget (Origine D-431): the trial converts, and
// Card stays false, so the workspace pays from its wallet.
func (s *Subscription) AddFunds(now time.Time) []Event { return s.convert(now, "wallet") }

// Convertible says whether a card or a funded wallet makes the subscription active: a trial, or
// one halted at its trial's end.
func (s *Subscription) Convertible() bool {
	return s.State == StateTrial || (s.State == StateHalted && s.Cause == CauseTrialEnded)
}

func (s *Subscription) convert(now time.Time, with string) []Event {
	if !s.Convertible() {
		return nil
	}
	wasHalted := s.State == StateHalted
	s.State, s.TrialEnds, s.HaltedAt, s.DeleteAt, s.Cause, s.Sent = StateActive, time.Time{}, time.Time{}, time.Time{}, "", nil
	out := []Event{s.event(EvTrialConverted, now, map[string]any{"band": s.BandKey})}
	if wasHalted {
		out = append(out, s.event(EvSubscriptionResumed, now, map[string]any{"reason": with}))
	}
	return out
}

// ExtendTrial moves a trial's end to until (staff): a trial goes on, and one that halted at its
// end, not yet deleted, runs again. The reminders before the new end are sent anew.
func (s *Subscription) ExtendTrial(until, now time.Time, by, reason string) ([]Event, error) {
	if !s.Convertible() {
		return nil, fmt.Errorf("%w: extending a trial in %s", ErrState, s.State)
	}
	if !until.After(now) || (s.State == StateTrial && !until.After(s.TrialEnds)) {
		return nil, fmt.Errorf("%w: the new end must be later than the trial's end and than now", ErrInvalid)
	}
	wasHalted := s.State == StateHalted
	s.State, s.TrialEnds, s.HaltedAt, s.DeleteAt, s.Cause, s.Sent = StateTrial, until.UTC(), time.Time{}, time.Time{}, "", nil
	out := []Event{s.event(EvTrialExtended, now, map[string]any{"trialEnds": s.TrialEnds, "by": by, "reason": reason})}
	if wasHalted {
		out = append(out, s.event(EvSubscriptionResumed, now, map[string]any{"reason": "trial_extended"}))
	}
	return out, nil
}

// WalletRemindersAt are when a workspace paying from its wallet is reminded to fund it in now's
// month, at 08:00 UTC: the 15th, the 22nd, three days before the month ends and its last day.
func WalletRemindersAt(now time.Time) []time.Time {
	start, end := PeriodStart(now), PeriodEnd(now)
	at := 8 * time.Hour
	return []time.Time{start.Add(14*day + at), start.Add(21*day + at), end.Add(-3*day + at), end.Add(-day + at)}
}

// walletReminderLate is how late a reminder may still go (a server that was down).
const walletReminderLate = 24 * time.Hour

// RemindWallet is the reminder due at now for a wallet holding have of the need the next month
// costs, or nil. Each goes once; one whose time passed while the wallet was full is not sent late.
func (s *Subscription) RemindWallet(now time.Time, need, have int64, currency string) []Event {
	if s.State != StateActive || s.Card || need <= 0 || have >= need {
		return nil
	}
	now = now.UTC()
	for _, at := range WalletRemindersAt(now) {
		if now.Before(at) || !now.Before(at.Add(walletReminderLate)) || !s.once("wallet-"+at.Format("2006-01-02")) {
			continue
		}
		end := PeriodEnd(now)
		return []Event{s.event(EvWalletReminder, now, map[string]any{"need": need, "have": max(have, 0), "short": need - have,
			"currency": currency, "renews": end, "daysLeft": int((end.Sub(now) + day - 1) / day)})}
	}
	return nil
}

// Postpone gives the workspace until at least until to pay, for a host that has no way to take a
// payment meanwhile: a trial or a grace runs on, and one that already halted, or was marked
// deleted, for want of a payment goes back to its trial or grace. The host must not call it once
// it has deleted the workspace's data. It reports whether anything changed.
func (s *Subscription) Postpone(until, now time.Time) ([]Event, bool) {
	until = until.UTC()
	switch {
	case s.State == StateTrial && s.TrialEnds.Before(until):
		s.TrialEnds, s.Sent = until, nil
		return nil, true
	case s.State == StateGrace && s.GraceEnds.Before(until):
		s.GraceEnds, s.Sent = until, nil
		return nil, true
	case s.State != StateHalted && s.State != StateDeleted:
		return nil, false
	case s.Cause == CauseTrialEnded:
		s.State, s.TrialEnds = StateTrial, until
	case s.Cause == CausePaymentFailed:
		s.State, s.GraceEnds = StateGrace, until
	default:
		return nil, false
	}
	s.HaltedAt, s.DeleteAt, s.Cause, s.Sent = time.Time{}, time.Time{}, "", nil
	return []Event{s.event(EvSubscriptionResumed, now, map[string]any{"reason": "postponed"})}, true
}

// RenewalFailed records a renewal charge that failed: an active subscription enters the
// 7-day grace, during which everything keeps running and the host retries (BG-17).
func (s *Subscription) RenewalFailed(now time.Time) ([]Event, error) {
	switch s.State {
	case StateGrace:
		return nil, nil
	case StateActive:
	default:
		return nil, fmt.Errorf("%w: renewal failed in %s", ErrState, s.State)
	}
	s.State, s.GraceEnds = StateGrace, now.UTC().Add(GraceDays*day)
	return []Event{s.event(EvGraceStarted, now, map[string]any{"graceEnds": s.GraceEnds})}, nil
}

// Paid records a charge that settled: a subscription in grace, or halted for a failed payment
// and not yet deleted, is active again.
func (s *Subscription) Paid(now time.Time) ([]Event, error) {
	switch {
	case s.State == StateGrace:
	case s.State == StateHalted && s.Cause == CausePaymentFailed:
	default:
		return nil, nil
	}
	s.State, s.GraceEnds, s.HaltedAt, s.DeleteAt, s.Cause, s.Sent = StateActive, time.Time{}, time.Time{}, time.Time{}, "", nil
	return []Event{s.event(EvSubscriptionResumed, now, map[string]any{"reason": "paid"})}, nil
}

// Downgrade sets a smaller band for the next renewal (BG-13); Renewed applies it.
func (s *Subscription) Downgrade(band Band) { s.NextBandKey = band.Key }

// Renewed applies a waiting downgrade and a waiting smaller seat count at the start of a month
// and returns the band key the new month runs on.
func (s *Subscription) Renewed() string {
	if s.NextBandKey != "" {
		s.BandKey, s.NextBandKey = s.NextBandKey, ""
	}
	if s.NextSeats > 0 {
		s.Seats, s.NextSeats = s.NextSeats, 0
	}
	return s.BandKey
}

// SeatsAtRenewal is the seat limit the next month starts with.
func (s *Subscription) SeatsAtRenewal() int {
	if s.NextSeats > 0 {
		return s.NextSeats
	}
	return s.Seats
}

// Tick moves the subscription along at now: trial reminders, the trial's end, the grace's end,
// notices before deletion and deletion itself. The host runs it often (hourly is plenty).
func (s *Subscription) Tick(now time.Time) []Event {
	now = now.UTC()
	var out []Event
	switch s.State {
	case StateTrial:
		for _, d := range TrialReminders {
			if !now.Before(s.TrialEnds.Add(-time.Duration(d)*day)) && now.Before(s.TrialEnds) && s.once(fmt.Sprintf("trial-%d", d)) {
				out = append(out, s.event(EvTrialReminder, now, map[string]any{"daysLeft": d, "trialEnds": s.TrialEnds}))
			}
		}
		if !now.Before(s.TrialEnds) && !s.Card {
			out = append(out, s.haltAccount(CauseTrialEnded, s.TrialEnds, TrialDeleteDays, now))
		}
	case StateGrace:
		if !now.Before(s.GraceEnds) {
			out = append(out, s.haltAccount(CausePaymentFailed, s.GraceEnds, PaymentDeleteDays, now))
		}
	}
	if s.State == StateHalted {
		for _, d := range DeleteNotices {
			if !now.Before(s.DeleteAt.Add(-time.Duration(d)*day)) && now.Before(s.DeleteAt) && s.once(fmt.Sprintf("delete-%d", d)) {
				out = append(out, s.event(EvDeleting, now, map[string]any{"daysLeft": d, "deleteAt": s.DeleteAt}))
			}
		}
		if !now.Before(s.DeleteAt) {
			s.State = StateDeleted
			out = append(out, s.event(EvDeleted, now, map[string]any{"cause": s.Cause}))
		}
	}
	return out
}

func (s *Subscription) haltAccount(cause string, at time.Time, deleteDays int, now time.Time) Event {
	s.State, s.Cause, s.HaltedAt, s.DeleteAt = StateHalted, cause, at, at.Add(time.Duration(deleteDays)*day)
	s.once("halted")
	return s.event(EvSubscriptionHalted, now, map[string]any{"cause": cause, "deleteAt": s.DeleteAt})
}

// Cancel stops the subscription because its host deleted the workspace (StateCancelled). A
// deleted or already cancelled one can't be cancelled.
func (s *Subscription) Cancel(now time.Time) ([]Event, error) {
	if s.State == StateDeleted || s.State == StateCancelled {
		return nil, ErrState
	}
	s.CancelledFrom, s.State, s.CancelledAt = s.State, StateCancelled, now.UTC()
	return []Event{s.event(EvCancelled, now, map[string]any{"from": string(s.CancelledFrom)})}, nil
}

// Reinstate takes a cancelled subscription back to the state it was cancelled in. Its dates
// stand: a trial or grace that ended meanwhile ends at the next Tick.
func (s *Subscription) Reinstate(now time.Time) ([]Event, error) {
	if s.State != StateCancelled || s.CancelledFrom == "" {
		return nil, ErrState
	}
	cancelled := s.CancelledAt
	s.State, s.CancelledFrom, s.CancelledAt = s.CancelledFrom, "", time.Time{}
	return []Event{s.event(EvReinstated, now, map[string]any{"state": string(s.State), "cancelledAt": cancelled})}, nil
}
