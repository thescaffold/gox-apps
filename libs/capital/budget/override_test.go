package budget

import (
	"testing"
	"time"
)

// O19 (Origine 0.4.7): a staff raise survives re-pricing. Penicent's ₦46,000 went back to the
// trial cap when a new database moved its trial to a bigger band.
func TestOverrideSurvivesRepricing(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-10", PolicyHalt, true, dec1)
	if ev, _ := a.Record(cat, item(t, cat, "pipeline-minute"), Units(10.0/0.006), dec1.Add(day)); !has(ev, EvHalted) {
		t.Fatalf("$10 spent: %v", types(ev))
	}
	ev := a.SetOverride(&Override{Amount: Dollars(40), Reason: "migration", Until: dec1.Add(20 * day)}, "staff-1", dec1.Add(day))
	near(t, "budget with the override", a.Amount, 40)
	if a.Halted || !has(ev, EvOverride) || !has(ev, EvResumed) {
		t.Fatalf("not resumed by the override: halted %v, %v", a.Halted, types(ev))
	}
	if a.Override.By != "staff-1" || a.Override.Base != Dollars(10) {
		t.Fatalf("override: %+v", a.Override)
	}
	// a bigger band in the trial: the trial cap ($12.50) is still below the override
	band, _ := cat.Band("o-25")
	a.TrialUpgrade(cat, band, band.Amount, dec1.Add(2*day))
	near(t, "budget after a trial upgrade", a.Amount, 40)
	near(t, "base after a trial upgrade", a.Override.Base, 12.50)
	// past Until the override ends and the computed budget is back, which halts again
	ev = a.Accrue(cat, dec1.Add(21*day))
	if a.Override != nil || !has(ev, EvOverrideEnded) {
		t.Fatalf("override still on past Until: %+v %v", a.Override, types(ev))
	}
	near(t, "budget after the override", a.Amount, 12.50)
	if a.Halted {
		t.Fatalf("$10 spent of $12.50 halted, events %v", types(ev))
	}
}

// Staff clear an override: the computed budget is back at once.
func TestOverrideCleared(t *testing.T) {
	cat := origine()
	a := mustOpen(t, cat, "o-10", PolicyHalt, true, dec1)
	a.SetOverride(&Override{Amount: Dollars(30), Reason: "r"}, "staff-1", dec1)
	near(t, "raised", a.Amount, 30)
	ev := a.SetOverride(nil, "staff-2", dec1.Add(time.Hour))
	near(t, "cleared", a.Amount, 10)
	if a.Override != nil || !has(ev, EvOverrideEnded) {
		t.Fatalf("not cleared: %+v %v", a.Override, types(ev))
	}
	if ev := a.SetOverride(nil, "staff-2", dec1.Add(2*time.Hour)); len(ev) != 0 {
		t.Fatalf("clearing nothing: %v", types(ev))
	}
}

// An override in force carries into a renewal and a card's conversion, and not once it ended.
func TestOverrideCarries(t *testing.T) {
	cat := origine()
	band, _ := cat.Band("o-10")
	a := mustOpen(t, cat, "o-10", PolicyHalt, false, dec1)
	a.SetOverride(&Override{Amount: Dollars(30), Reason: "r", Until: dec1.AddDate(0, 1, 10)}, "staff", dec1)
	next, _, err := a.Renew(cat, band, dec1.AddDate(0, 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if next.Override == nil {
		t.Fatal("the renewal dropped an override still in force")
	}
	near(t, "renewed budget", next.Amount, 30)
	later, _, err := next.Renew(cat, band, dec1.AddDate(0, 2, 0))
	if err != nil {
		t.Fatal(err)
	}
	if later.Override != nil || later.Amount != Dollars(10) {
		t.Fatalf("an ended override carried: %+v %d", later.Override, later.Amount)
	}
	trial := mustOpen(t, cat, "o-10", PolicyHalt, true, dec1)
	trial.SetOverride(&Override{Amount: Dollars(30), Reason: "r"}, "staff", dec1)
	conv, _, err := trial.Convert(cat, band, dec1.Add(15*day))
	if err != nil {
		t.Fatal(err)
	}
	if conv.Override == nil || conv.Amount != Dollars(30) {
		t.Fatalf("conversion: %+v %d", conv.Override, conv.Amount)
	}
}

// D-422: a trial that reaches its budget keeps running for the catalogue's grace, says so once,
// and halts when the grace ends; new reservations are still refused at the limit.
func TestTrialGrace(t *testing.T) {
	cat := origine()
	cat.TrialGraceHours = 72
	a := mustOpen(t, cat, "o-10", PolicyHalt, true, dec1)
	db := item(t, cat, "db-xs")
	if _, err := a.Start(cat, "db1", db, 1, dec1); err != nil {
		t.Fatal(err)
	}
	ev, err := a.Record(cat, item(t, cat, "pipeline-minute"), Units(10.0/0.006), dec1.Add(day))
	if err != nil {
		t.Fatal(err)
	}
	if a.Halted || a.GraceUntil == nil || !has(ev, EvTrialGrace) {
		t.Fatalf("at the budget: halted %v, grace %v, %v", a.Halted, a.GraceUntil, types(ev))
	}
	if want := dec1.Add(day + 72*time.Hour); !a.GraceUntil.Equal(want) {
		t.Fatalf("grace until %v, want %v", a.GraceUntil, want)
	}
	if d := a.Check(cat, db, 1, dec1.Add(day+time.Hour)); d.Allow {
		t.Fatalf("a new database in the grace: %+v", d)
	}
	if ev := a.Accrue(cat, dec1.Add(2*day)); a.Halted || has(ev, EvTrialGrace) {
		t.Fatalf("a day into the grace: halted %v, %v", a.Halted, types(ev))
	}
	if ev := a.Accrue(cat, dec1.Add(4*day+time.Minute)); !a.Halted || !has(ev, EvHalted) {
		t.Fatalf("past the grace: halted %v, %v", a.Halted, types(ev))
	}
	// without TrialGraceHours a trial halts at once
	plain := origine()
	b := mustOpen(t, plain, "o-10", PolicyHalt, true, dec1)
	if ev, _ := b.Record(plain, item(t, plain, "pipeline-minute"), Units(10.0/0.006), dec1.Add(day)); !has(ev, EvHalted) {
		t.Fatalf("no grace configured: %v", types(ev))
	}
}
