package budget

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Policy is what a workspace chose for when its budget is used up (BG-9).
type Policy string

const (
	// PolicyHalt halts at 100%: new use is refused and running items pause.
	PolicyHalt Policy = "halt"
	// PolicyContinue goes on at catalogue prices, charged in steps, up to the overage cap.
	PolicyContinue Policy = "continue"
)

// Defaults (BG-8, BG-31, §6).
const (
	// DefaultStepBP: overage is charged each time 25% of the band is crossed.
	DefaultStepBP = 2_500
	// DefaultOverageCap: overage stops at 2× the band (so a month costs at most 3× the band),
	// then the budget halts as PolicyHalt does.
	DefaultOverageCap = 2
	// AbsorbBP: on a halt, late-counted usage past 100% is absorbed up to 2% of the band.
	AbsorbBP = 200
)

// DefaultThresholds are the alerts every budget has: 90% and 100% (BG-8).
var DefaultThresholds = []int{9_000, 10_000}

// Halt reasons on EvHalted.
const (
	ReasonBudget     = "budget"
	ReasonOverageCap = "overage_cap"
	ReasonGroup      = "group"
)

// Running is an hourly item that is on (an app instance, a database node).
type Running struct {
	SKU   string    `json:"sku"`
	Price int64     `json:"price"` // per hour per unit, fixed when it started
	Qty   int64     `json:"qty"`   // units, micro (two nodes: 2 × Micro)
	Since time.Time `json:"since"` // accrued up to here
}

// Account is one budget of one workspace for one calendar month: the band's, or an add-on's.
// The host stores it as it is (JSON is fine) and calls its methods under a per-workspace lock.
type Account struct {
	Workspace string `json:"workspace"`
	Product   string `json:"product"`
	Budget    string `json:"budget,omitempty"`
	Currency  string `json:"currency"`
	Period    string `json:"period"`

	BandKey    string `json:"bandKey"`
	BandAmount int64  `json:"bandAmount"` // the band's monthly price (for MinBand)
	// Amount is this month's budget: the band, capped in a trial, raised by an upgrade.
	Amount int64  `json:"amount"`
	Trial  bool   `json:"trial,omitempty"`
	Policy Policy `json:"policy"`

	StepBP     int   `json:"stepBP,omitempty"`     // 0 is DefaultStepBP
	OverageCap int   `json:"overageCap,omitempty"` // in bands; 0 is DefaultOverageCap
	Thresholds []int `json:"thresholds,omitempty"` // nil is DefaultThresholds; extra ones are custom

	Reserved int64 `json:"reserved"` // charged at the start of the month or when held
	Used     int64 `json:"used"`     // usage, beyond what is included
	Absorbed int64 `json:"absorbed"` // overshoot forgiven on a halt (AbsorbBP)

	Included  map[string]int64   `json:"included,omitempty"`  // left this month, by SKU, micro
	Lines     map[string]int64   `json:"lines,omitempty"`     // cost by SKU, for the invoice
	GroupCaps map[string]int64   `json:"groupCaps,omitempty"` // trial caps by group
	GroupUsed map[string]int64   `json:"groupUsed,omitempty"`
	Running   map[string]Running `json:"running,omitempty"` // by entity id
	// Held is what is reserved and held (seats, packs, storage on hand), by SKU, micro: renewal
	// and a trial's conversion reserve it again.
	Held map[string]int64 `json:"held,omitempty"`

	Crossed      map[int]bool    `json:"crossed,omitempty"`
	Forecasted   bool            `json:"forecasted,omitempty"`
	StepsCharged int             `json:"stepsCharged,omitempty"`
	Halted       bool            `json:"halted,omitempty"`
	HaltReason   string          `json:"haltReason,omitempty"`
	GroupHalted  map[string]bool `json:"groupHalted,omitempty"`

	// Override is a staff raise of the limit (override.go); nil is none.
	Override *Override `json:"override,omitempty"`
	// GraceHours is how long a trial at its budget keeps running (the catalogue's
	// TrialGraceHours), GraceUntil when the grace that started ends.
	GraceHours int        `json:"graceHours,omitempty"`
	GraceUntil *time.Time `json:"graceUntil,omitempty"`
}

// ErrNoPrice: the item or band has no price in the account's currency.
var ErrNoPrice = errors.New("budget: no price in this currency")

// ErrInvalid is a request that does not fit the item or the account: usage recorded on an
// hourly item, an "upgrade" to a smaller band, an unknown policy.
var ErrInvalid = errors.New("budget: invalid")

// Open starts band's budget for the month now falls in. A trial's budget is the lower of the
// band and the catalogue's trial cap (BG-30), with the trial's group caps, and always halts at
// 100% (no card, no overage). Reserved items are added with Reserve after.
func Open(cat *Catalog, ws string, band Band, currency string, policy Policy, trial bool, now time.Time) (*Account, error) {
	if currency == "" {
		currency = cat.Currency
	}
	if policy != "" && policy != PolicyHalt && policy != PolicyContinue {
		return nil, fmt.Errorf("%w: unknown policy %q", ErrInvalid, policy)
	}
	amount, ok := band.AmountIn(currency, cat.Currency)
	if !ok {
		return nil, fmt.Errorf("%w: band %s in %s", ErrNoPrice, band.Key, currency)
	}
	a := &Account{
		Workspace: ws, Product: cat.Product, Budget: band.Budget, Currency: currency, Period: Period(now),
		BandKey: band.Key, BandAmount: amount, Amount: amount, Trial: trial, Policy: policy,
		Included: copyMap(band.Included),
	}
	if a.Policy == "" {
		a.Policy = PolicyHalt
	}
	if trial {
		a.Amount = trialAmount(cat, currency, amount)
		a.GroupCaps = copyMap(cat.TrialGroupCaps)
		a.GraceHours = cat.TrialGraceHours
	}
	return a, nil
}

// trialAmount is a trial's budget for a band of amount: the lower of the band and the
// catalogue's trial cap in currency (BG-30).
func trialAmount(cat *Catalog, currency string, amount int64) int64 {
	limit := cat.TrialCap
	if currency != cat.Currency && cat.TrialCapPrices != nil {
		limit = cat.TrialCapPrices[currency]
	}
	if limit > 0 && limit < amount {
		return limit
	}
	return amount
}

// TrialUpgrade moves a trial to a bigger band of amount: nothing is charged, and the trial's
// budget becomes the lower of the new band and the trial cap (BG-30), so a trial halted at the
// old one runs again when the new one is larger than what it spent.
func (a *Account) TrialUpgrade(cat *Catalog, band Band, amount int64, now time.Time) []Event {
	a.BandKey, a.BandAmount = band.Key, amount
	a.Reprice(trialAmount(cat, a.Currency, amount)) // a staff override stays (D-422)
	for th := range a.Crossed {
		if a.Spent() < mulDiv(a.Amount, int64(th), 10_000) {
			delete(a.Crossed, th)
		}
	}
	a.Forecasted = false
	var out []Event
	if a.Halted && a.Spent() < a.Amount {
		a.Halted, a.HaltReason, a.Absorbed = false, "", 0
		out = append(out, a.event(EvResumed, now, map[string]any{"reason": "upgrade"}))
	}
	return append(out, a.evaluate(now)...)
}

// Spent is what this month has drawn: reservations and usage.
func (a *Account) Spent() int64 { return a.Reserved + a.Used }

// Remaining is what is left of the budget (negative past 100%).
func (a *Account) Remaining() int64 { return a.Amount - a.Spent() }

// Overage is what is billable past the budget: past 100%, less what was absorbed.
func (a *Account) Overage() int64 {
	if o := a.Spent() - a.Amount - a.Absorbed; o > 0 {
		return o
	}
	return 0
}

func (a *Account) step() int64 {
	bp := a.StepBP
	if bp <= 0 {
		bp = DefaultStepBP
	}
	return mulDiv(a.Amount, int64(bp), 10_000)
}

func (a *Account) overageCap() int64 {
	n := a.OverageCap
	if n <= 0 {
		n = DefaultOverageCap
	}
	return a.Amount * int64(n)
}

// canContinue: only a paid, carded budget may run past 100% (a trial or a free band halts).
func (a *Account) canContinue() bool {
	return a.Policy == PolicyContinue && !a.Trial && a.Amount > 0
}

func (a *Account) priceOf(cat *Catalog, it Item) (int64, error) {
	p, ok := it.PriceIn(a.Currency, cat.Currency)
	if !ok {
		return 0, fmt.Errorf("%w: %s in %s", ErrNoPrice, it.SKU, a.Currency)
	}
	return p, nil
}

// useIncluded takes qty from the month's inclusion for sku and returns what is left to pay for.
func (a *Account) useIncluded(sku string, qty int64) int64 {
	left := a.Included[sku]
	if left <= 0 {
		return qty
	}
	take := min(left, qty)
	a.Included[sku] = left - take
	return qty - take
}

// Reserve charges a held item for the rest of the month now falls in (in full at its start):
// seats, packs, flat items and storage on hand (BG-6, BG-19). qty is in micro-units (3 seats
// is 3 × Micro, 40 GB is 40 × Micro).
func (a *Account) Reserve(cat *Catalog, it Item, qty int64, now time.Time) ([]Event, error) {
	if it.Kind == Licence || it.Kind == Hourly || it.Kind == Counted {
		return nil, fmt.Errorf("%w: %s (%s) is not reserved", ErrInvalid, it.SKU, it.Kind)
	}
	price, err := a.priceOf(cat, it)
	if err != nil {
		return nil, err
	}
	if a.Held == nil {
		a.Held = map[string]int64{}
	}
	a.Held[it.SKU] += qty
	qty = a.useIncluded(it.SKU, qty)
	cost := Prorate(Cost(price, qty), now)
	a.Reserved += cost
	a.addLine(it.SKU, cost)
	return a.evaluate(now), nil
}

// Release lowers what is held of sku (a seat removed, storage deleted) from the next month on:
// what was reserved for this month is not refunded.
func (a *Account) Release(sku string, qty int64) {
	if left := a.Held[sku] - qty; left > 0 {
		a.Held[sku] = left
	} else {
		delete(a.Held, sku)
	}
}

// reserveHeld reserves held into a from now (renewal, conversion).
func (a *Account) reserveHeld(cat *Catalog, held map[string]int64, now time.Time) ([]Event, error) {
	skus := make([]string, 0, len(held))
	for sku := range held {
		skus = append(skus, sku)
	}
	sort.Strings(skus)
	var out []Event
	for _, sku := range skus {
		it, ok := cat.Item(sku, now)
		if !ok {
			continue // withdrawn from the catalogue: no longer held
		}
		ev, err := a.Reserve(cat, it, held[sku], now)
		if err != nil {
			return nil, err
		}
		out = append(out, ev...)
	}
	return out, nil
}

// Convert turns a trial's account into a paid one when a card is added (BG-11): from now to
// the month's end the budget is the band prorated (what the host charges), the trial's own
// spending is not carried over, running items carry on from now and held items are reserved
// for the rest of the month.
func (a *Account) Convert(cat *Catalog, band Band, now time.Time) (*Account, []Event, error) {
	a.Accrue(cat, now)
	next, err := Open(cat, a.Workspace, band, a.Currency, a.Policy, false, now)
	if err != nil {
		return nil, nil, err
	}
	next.Amount = Prorate(next.BandAmount, now)
	next.StepBP, next.OverageCap, next.Thresholds = a.StepBP, a.OverageCap, a.Thresholds
	a.carryOverride(next, now)
	for id, r := range a.Running {
		if next.Running == nil {
			next.Running = map[string]Running{}
		}
		r.Since = now.UTC()
		next.Running[id] = r
	}
	out, err := next.reserveHeld(cat, a.Held, now)
	if err != nil {
		return nil, nil, err
	}
	if a.Halted || len(a.GroupHalted) > 0 {
		out = append([]Event{next.event(EvResumed, now, map[string]any{"reason": "card"})}, out...)
	}
	return next, out, nil
}

// Record charges counted usage after it happened (emails, minutes, lookups, credits), and
// GBMonth growth for the rest of the month. It is never refused: refusing is Check's job.
func (a *Account) Record(cat *Catalog, it Item, qty int64, now time.Time) ([]Event, error) {
	price, err := a.priceOf(cat, it)
	if err != nil {
		return nil, err
	}
	qty = a.useIncluded(it.SKU, qty)
	cost := Cost(price, qty)
	switch it.Kind {
	case GBMonth, SeatDay, FlatMonthly:
		cost = Prorate(cost, now)
	case Hourly:
		// hours already run, reported by the host (qty in micro-hours): Origine's reporters count
		// instance hours per size every few minutes; Start and Stop are the other way
	case Licence:
		return nil, fmt.Errorf("%w: %s (%s) is charged by its licence terms, not recorded", ErrInvalid, it.SKU, it.Kind)
	}
	a.charge(it, cost)
	return a.evaluate(now), nil
}

// Start begins accruing an hourly item for entity (an app instance's id) from now.
func (a *Account) Start(cat *Catalog, entity string, it Item, qty int64, now time.Time) ([]Event, error) {
	if it.Kind != Hourly {
		return nil, fmt.Errorf("%w: %s is %s, not hourly", ErrInvalid, it.SKU, it.Kind)
	}
	price, err := a.priceOf(cat, it)
	if err != nil {
		return nil, err
	}
	ev := a.Accrue(cat, now)
	if a.Running == nil {
		a.Running = map[string]Running{}
	}
	a.Running[entity] = Running{SKU: it.SKU, Price: price, Qty: qty, Since: now.UTC()}
	return ev, nil
}

// Stop accrues entity up to now and stops it.
func (a *Account) Stop(cat *Catalog, entity string, now time.Time) []Event {
	ev := a.Accrue(cat, now)
	delete(a.Running, entity)
	return ev
}

// microHours is d in micro-hours.
func microHours(d time.Duration) int64 { return int64(d) / int64(time.Hour/time.Duration(Micro)) }

// Accrue charges every running item up to now (never past the month's end).
func (a *Account) Accrue(cat *Catalog, now time.Time) []Event {
	if end := PeriodEnd(PeriodStartOf(a.Period)); now.After(end) {
		now = end
	}
	ids := make([]string, 0, len(a.Running))
	for id := range a.Running {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := a.Running[id]
		if !now.After(r.Since) {
			continue
		}
		hours := Cost(r.Qty, microHours(now.Sub(r.Since))) // unit-hours, micro
		hours = a.useIncluded(r.SKU, hours)
		it, _ := cat.Item(r.SKU, r.Since)
		if it.SKU == "" {
			it = Item{SKU: r.SKU}
		}
		a.charge(it, Cost(r.Price, hours))
		r.Since = now.UTC()
		a.Running[id] = r
	}
	if a.Trial {
		a.GraceHours = cat.TrialGraceHours // a trial opened before the catalogue had it
	}
	return append(a.expireOverride(now), a.evaluate(now)...)
}

// burn is what running items cost an hour.
func (a *Account) burn() int64 {
	var b int64
	for _, r := range a.Running {
		b += Cost(r.Price, r.Qty)
	}
	return b
}

func (a *Account) charge(it Item, cost int64) {
	if cost <= 0 {
		return
	}
	a.Used += cost
	a.addLine(it.SKU, cost)
	if it.Group != "" {
		if a.GroupUsed == nil {
			a.GroupUsed = map[string]int64{}
		}
		a.GroupUsed[it.Group] += cost
	}
}

func (a *Account) addLine(sku string, cost int64) {
	if cost <= 0 {
		return
	}
	if a.Lines == nil {
		a.Lines = map[string]int64{}
	}
	a.Lines[sku] += cost
}

// amounts adds what an alert names to data (Origine D-380): amount, what can be spent this month
// (a trial's cap in a trial); bandAmount, the budget paid for; trial; and the currency.
func (a *Account) amounts(data map[string]any) map[string]any {
	data["amount"], data["bandAmount"], data["currency"] = a.Amount, a.BandAmount, a.Currency
	if a.Trial {
		data["trial"] = true
	}
	return data
}

func (a *Account) event(typ string, now time.Time, data map[string]any) Event {
	return Event{Type: typ, Workspace: a.Workspace, Product: a.Product, Budget: a.Budget, At: now.UTC(), Data: data}
}

// evaluate turns the account's numbers into alerts, steps and halts, once each.
func (a *Account) evaluate(now time.Time) []Event {
	var out []Event
	spent := a.Spent()
	if a.GraceUntil != nil && spent < a.Amount {
		a.GraceUntil = nil // room again: a later grace starts afresh
	}
	if a.Amount > 0 {
		ths := a.Thresholds
		if len(ths) == 0 {
			ths = DefaultThresholds
		}
		ths = append([]int(nil), ths...)
		sort.Ints(ths)
		for _, th := range ths {
			if !a.Crossed[th] && spent >= mulDiv(a.Amount, int64(th), 10_000) {
				if a.Crossed == nil {
					a.Crossed = map[int]bool{}
				}
				a.Crossed[th] = true
				out = append(out, a.event(EvThreshold, now, a.amounts(map[string]any{"thresholdBP": th, "spent": spent})))
			}
		}
		if f := a.Forecast(now); !a.Forecasted && spent < a.Amount && f > a.Amount {
			a.Forecasted = true
			out = append(out, a.event(EvForecast, now, a.amounts(map[string]any{"forecast": f})))
		}
	}
	for g, limit := range a.GroupCaps {
		if limit > 0 && a.GroupUsed[g] >= limit && !a.GroupHalted[g] {
			if a.GroupHalted == nil {
				a.GroupHalted = map[string]bool{}
			}
			a.GroupHalted[g] = true
			out = append(out, a.event(EvHalted, now, map[string]any{"reason": ReasonGroup, "group": g}))
		}
	}
	if spent < a.Amount || (a.Amount == 0 && spent == 0) {
		return out
	}
	if !a.canContinue() {
		// late-counted usage past 100% is forgiven up to AbsorbBP of the band, then billed
		a.Absorbed = min(spent-a.Amount, mulDiv(a.Amount, AbsorbBP, 10_000))
		if a.Halted {
			return out
		}
		if grace, ev := a.inGrace(now); grace {
			return append(out, ev...) // a trial's grace before it halts (D-422)
		}
		return append(out, a.halt(ReasonBudget, now))
	}
	if a.Halted {
		return out
	}
	over, step := a.Overage(), a.step()
	for step > 0 && over >= int64(a.StepsCharged+1)*step && int64(a.StepsCharged+1)*step <= a.overageCap() {
		a.StepsCharged++
		out = append(out, a.event(EvOverageStep, now, map[string]any{"amount": step, "step": a.StepsCharged}))
	}
	if over >= a.overageCap() {
		out = append(out, a.halt(ReasonOverageCap, now))
	}
	return out
}

func (a *Account) halt(reason string, now time.Time) Event {
	a.Halted, a.HaltReason = true, reason
	return a.event(EvHalted, now, a.amounts(map[string]any{"reason": reason, "spent": a.Spent()}))
}

// Forecast is the month's spending at its pace so far: reservations in full, usage scaled
// from the time gone to the whole month, plus what running items will cost until the month
// ends (Origine's forecast, metering spend.go).
func (a *Account) Forecast(now time.Time) int64 {
	start := PeriodStartOf(a.Period)
	end := PeriodEnd(start)
	total, gone := end.Sub(start), now.Sub(start)
	if gone > total {
		gone = total
	}
	var used int64
	if gone > 0 {
		// running items are projected below; scale only what has been used
		used = mulDiv(a.Used, int64(total), int64(gone))
		if r := a.runningSoFar(); r > 0 {
			used = used - mulDiv(r, int64(total), int64(gone)) + r
		}
	}
	return a.Reserved + used + Cost(a.burn(), microHours(end.Sub(now)))
}

// runningSoFar is what running items have accrued this month: their part of Used, which is
// projected by their burn, not scaled by pace.
func (a *Account) runningSoFar() int64 {
	var s int64
	seen := map[string]bool{}
	for _, r := range a.Running {
		if !seen[r.SKU] {
			seen[r.SKU] = true
			s += a.Lines[r.SKU]
		}
	}
	return min(s, a.Used)
}

// Decision is Check's answer (BG-10).
type Decision struct {
	Allow bool `json:"allow"`
	// Warn: allowed, but the budget runs out before the month ends; HoursLeft says when.
	Warn      bool    `json:"warn,omitempty"`
	HoursLeft float64 `json:"hoursLeft,omitempty"`
	// Reason when refused: halted, grace (a trial at its budget), group, min_band.
	Reason string `json:"reason,omitempty"`
	// Monthly is what the month would cost with it; Suggest is the smallest band that covers
	// it ("" when only a custom band does, or when nothing needs to change).
	Monthly int64  `json:"monthly"`
	Suggest string `json:"suggest,omitempty"`
}

// Check says whether qty of it may start or be used now, and warns when it would use the
// budget up before the month ends: "This uses up your budget in 15 hours. The $50 band covers
// it." It changes nothing.
func (a *Account) Check(cat *Catalog, it Item, qty int64, now time.Time) Decision {
	price, err := a.priceOf(cat, it)
	if err != nil {
		return Decision{Reason: "no_price"}
	}
	d := Decision{Allow: true}
	end := PeriodEnd(PeriodStartOf(a.Period))
	toEnd := end.Sub(now)
	var hourly, once int64
	switch it.Kind {
	case Hourly:
		hourly = Cost(price, qty)
	case Counted:
		once = Cost(price, max(qty-a.Included[it.SKU], 0))
	default:
		once = Prorate(Cost(price, max(qty-a.Included[it.SKU], 0)), now)
	}
	d.Monthly = a.Forecast(now) + once + Cost(hourly, microHours(toEnd))
	if d.Monthly > a.Amount {
		if b, ok := cat.BandFor(a.Budget, a.Currency, d.Monthly); ok && b.Key != a.BandKey {
			d.Suggest = b.Key
		}
	}
	switch {
	case it.MinBand > 0 && !cat.meetsMin(a.BandKey, a.BandAmount, it.MinBand, a.Currency):
		d.Allow, d.Reason = false, "min_band"
		if b, ok := cat.bandFor(a.Budget, a.Currency, d.Monthly, it.MinBand); ok {
			d.Suggest = b.Key
		}
		return d
	case it.Halt == Keep:
		return d
	case a.Halted:
		d.Allow, d.Reason = false, "halted"
		return d
	case a.GraceUntil != nil:
		// a trial in its grace keeps what runs, nothing new (D-422)
		d.Allow, d.Reason = false, "grace"
		return d
	case it.Group != "" && a.GroupHalted[it.Group]:
		d.Allow, d.Reason = false, "group"
		return d
	}
	limit := a.Amount
	if a.canContinue() {
		limit += a.overageCap()
	}
	left := limit - a.Spent() - once
	if burn := a.burn() + hourly; burn > 0 {
		hours := float64(left) / float64(burn)
		if hours < toEnd.Hours() {
			d.Warn, d.HoursLeft = true, max(hours, 0)
		}
	} else if left < 0 {
		d.Warn = true
	}
	return d
}

// Upgrade moves to a bigger band now (BG-13): it returns the charge for the rest of the month
// (the difference, prorated), which also raises this month's budget, and resumes a halted
// budget that now has room.
func (a *Account) Upgrade(cat *Catalog, band Band, now time.Time) (int64, []Event, error) {
	amount, ok := band.AmountIn(a.Currency, cat.Currency)
	if !ok {
		return 0, nil, fmt.Errorf("%w: band %s in %s", ErrNoPrice, band.Key, a.Currency)
	}
	if amount <= a.BandAmount {
		return 0, nil, fmt.Errorf("%w: %s is not bigger than %s; a downgrade waits for renewal", ErrInvalid, band.Key, a.BandKey)
	}
	charge := Prorate(amount-a.BandAmount, now)
	a.BandKey, a.BandAmount = band.Key, amount
	a.Reprice(a.Base() + charge)
	// thresholds are of the new amount: forget the ones no longer crossed
	for th := range a.Crossed {
		if a.Spent() < mulDiv(a.Amount, int64(th), 10_000) {
			delete(a.Crossed, th)
		}
	}
	a.Forecasted = false
	var out []Event
	if a.Halted && a.Spent() < a.Amount {
		a.Halted, a.HaltReason, a.Absorbed = false, "", 0
		out = append(out, a.event(EvResumed, now, map[string]any{"reason": "upgrade"}))
	}
	return charge, append(out, a.evaluate(now)...), nil
}

// Invoice is a closed month.
type Invoice struct {
	Workspace string           `json:"workspace"`
	Product   string           `json:"product"`
	Budget    string           `json:"budget,omitempty"`
	Period    string           `json:"period"`
	Currency  string           `json:"currency"`
	BandKey   string           `json:"bandKey"`
	Amount    int64            `json:"amount"`
	Lines     map[string]int64 `json:"lines,omitempty"`
	Spent     int64            `json:"spent"`
	Absorbed  int64            `json:"absorbed,omitempty"`
	Overage   int64            `json:"overage"`        // all of it
	Charged   int64            `json:"overageCharged"` // in steps during the month
	Due       int64            `json:"overageDue"`     // what the month's last charge takes
}

// Close accrues running items to the month's end and totals it. The band itself was charged
// at the start of the month; Due is the overage not yet charged in steps.
func (a *Account) Close(cat *Catalog) Invoice {
	end := PeriodEnd(PeriodStartOf(a.Period))
	a.Accrue(cat, end)
	charged := int64(a.StepsCharged) * a.step()
	over := min(a.Overage(), a.overageCap())
	if !a.canContinue() {
		over = a.Overage() // a halted budget's late usage past the absorbed share
	}
	return Invoice{
		Workspace: a.Workspace, Product: a.Product, Budget: a.Budget, Period: a.Period, Currency: a.Currency,
		BandKey: a.BandKey, Amount: a.Amount, Lines: copyMap(a.Lines), Spent: a.Spent(), Absorbed: a.Absorbed,
		Overage: over, Charged: charged, Due: max(over-charged, 0),
	}
}

// Renew opens the next month on band (the same one, or a downgrade that waited, BG-13): the
// budget starts over, unused budget is lost (BG-12), running items carry on from the month's
// start, and a budget halt ends. The caller then reserves what is held (Reserve).
func (a *Account) Renew(cat *Catalog, band Band, now time.Time) (*Account, []Event, error) {
	next, err := Open(cat, a.Workspace, band, a.Currency, a.Policy, false, now)
	if err != nil {
		return nil, nil, err
	}
	next.StepBP, next.OverageCap, next.Thresholds = a.StepBP, a.OverageCap, a.Thresholds
	a.carryOverride(next, now)
	start := PeriodStart(now)
	for id, r := range a.Running {
		if next.Running == nil {
			next.Running = map[string]Running{}
		}
		if it, ok := cat.Item(r.SKU, start); ok {
			if p, ok := it.PriceIn(next.Currency, cat.Currency); ok {
				r.Price = p // a new catalogue version applies from the new month
			}
		}
		r.Since = start
		next.Running[id] = r
	}
	var out []Event
	if a.Halted || len(a.GroupHalted) > 0 {
		out = append(out, next.event(EvResumed, now, map[string]any{"reason": "renewal"}))
	}
	held, err := next.reserveHeld(cat, a.Held, start)
	if err != nil {
		return nil, nil, err
	}
	out = append(out, held...)
	return next, append(out, next.Accrue(cat, now)...), nil
}

// PeriodStartOf parses a Period ("2026-12") back to its start.
func PeriodStartOf(period string) time.Time {
	t, err := time.Parse("2006-01", period)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func copyMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
