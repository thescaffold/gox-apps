package budget

import (
	"strings"
	"testing"
	"time"
)

func tick(s *Subscription, at time.Time) string { return strings.Join(types(s.Tick(at)), " ") }

// BG-11, BG-18: reminders on days 11 and 13, a halt on day 14, notices, deletion on day 28.
func TestTrialWithoutCard(t *testing.T) {
	cat := origine()
	s := StartTrial("ws1", "origine", mustBand(t, cat, "o-25"), dec1)
	if s.State != StateTrial || !s.TrialEnds.Equal(dec1.Add(14*day)) {
		t.Fatalf("trial %+v", s)
	}
	if got := tick(s, dec1.Add(10*day)); got != "" {
		t.Errorf("day 10: %s", got)
	}
	if got := tick(s, dec1.Add(11*day)); got != EvTrialReminder {
		t.Errorf("day 11: %s", got)
	}
	if got := tick(s, dec1.Add(11*day+time.Hour)); got != "" {
		t.Errorf("reminder repeated: %s", got)
	}
	if got := tick(s, dec1.Add(13*day)); got != EvTrialReminder {
		t.Errorf("day 13: %s", got)
	}
	if got := tick(s, dec1.Add(14*day)); got != EvSubscriptionHalted {
		t.Errorf("day 14: %s", got)
	}
	if s.State != StateHalted || s.Cause != CauseTrialEnded || !s.DeleteAt.Equal(dec1.Add(28*day)) {
		t.Fatalf("halted %+v", s)
	}
	if got := tick(s, dec1.Add(25*day)); got != EvDeleting {
		t.Errorf("3 days before deletion: %s", got)
	}
	if got := tick(s, dec1.Add(27*day)); got != EvDeleting {
		t.Errorf("1 day before deletion: %s", got)
	}
	if got := tick(s, dec1.Add(28*day)); got != EvDeleted || s.State != StateDeleted {
		t.Errorf("day 28: %s %s", got, s.State)
	}
}

func TestCardBeforeDeletionResumes(t *testing.T) {
	cat := origine()
	s := StartTrial("ws1", "origine", mustBand(t, cat, "o-25"), dec1)
	s.Tick(dec1.Add(14 * day))
	ev, _ := s.AddCard(dec1.Add(20 * day))
	if got := strings.Join(types(ev), " "); got != EvTrialConverted+" "+EvSubscriptionResumed+":card" {
		t.Errorf("card after the halt: %s", got)
	}
	if s.State != StateActive || !s.DeleteAt.IsZero() {
		t.Errorf("%+v", s)
	}
	if got := tick(s, dec1.Add(60*day)); got != "" {
		t.Errorf("an active subscription ticks quietly: %s", got)
	}
}

func TestFreeBandStartsActive(t *testing.T) {
	cat := origine()
	if s := StartTrial("ws1", "origine", mustBand(t, cat, "o-free"), dec1); s.State != StateActive || !s.TrialEnds.IsZero() {
		t.Errorf("free band: %+v", s)
	}
}

// BG-17: a failed renewal gets 7 days of grace, then halts, then is deleted 7 days later.
func TestFailedRenewal(t *testing.T) {
	cat := origine()
	s := StartTrial("ws1", "origine", mustBand(t, cat, "o-25"), dec1)
	s.AddCard(dec1.Add(day))
	jan1 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	ev, err := s.RenewalFailed(jan1)
	if err != nil || s.State != StateGrace || !has(ev, EvGraceStarted) {
		t.Fatalf("grace: %v %v %+v", err, types(ev), s)
	}
	if got := tick(s, jan1.Add(6*day)); got != "" {
		t.Errorf("day 6 of grace: %s", got)
	}
	if got := tick(s, jan1.Add(7*day)); got != EvSubscriptionHalted || s.Cause != CausePaymentFailed {
		t.Errorf("grace over: %s %s", got, s.Cause)
	}
	if !s.DeleteAt.Equal(jan1.Add(14 * day)) {
		t.Errorf("delete at %v", s.DeleteAt)
	}
	ev, _ = s.Paid(jan1.Add(10 * day))
	if !has(ev, EvSubscriptionResumed) || s.State != StateActive {
		t.Errorf("paid while halted: %v %s", types(ev), s.State)
	}
	if _, err := (&Subscription{State: StateTrial}).RenewalFailed(jan1); err == nil {
		t.Error("a trial has no renewal to fail")
	}
}

func TestDowngradeWaitsForRenewal(t *testing.T) {
	cat := origine()
	s := StartTrial("ws1", "origine", mustBand(t, cat, "o-50"), dec1)
	s.Downgrade(mustBand(t, cat, "o-25"))
	if s.BandKey != "o-50" {
		t.Error("downgrade applied early")
	}
	if got := s.Renewed(); got != "o-25" || s.NextBandKey != "" {
		t.Errorf("renewed on %s", got)
	}
}
