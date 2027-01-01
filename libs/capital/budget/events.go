package budget

import "time"

// Event types the engine returns for the host to store, publish and act on. The host's
// handlers do the product's part: send mail, scale apps to zero, delete data (§6).
const (
	// EvThreshold: spending crossed an alert threshold (BG-8); Data "thresholdBP", "spent".
	EvThreshold = "budget.threshold.crossed"
	// EvForecast: at this pace the budget runs out before the month ends; Data "forecast".
	EvForecast = "budget.forecast.over"
	// EvHalted: the budget halted (BG-9); Data "reason": budget, overage_cap or group, and
	// "group" for a group.
	EvHalted = "budget.halted"
	// EvResumed: a halted budget runs again (renewal, upgrade).
	EvResumed = "budget.resumed"
	// EvOverageStep: overage crossed a step and that step is to be charged now (BG-31);
	// Data "amount", "step".
	EvOverageStep = "budget.overage.step"

	// EvTrialReminder: the trial ends soon, add a card (BG-11); Data "daysLeft".
	EvTrialReminder = "budget.trial.reminder"
	// EvTrialConverted: a card was added; the host charges the rest of the month (Prorate).
	EvTrialConverted = "budget.trial.converted"
	// EvGraceStarted: a renewal charge failed; retries run until Data "graceEnds" (BG-17).
	EvGraceStarted = "budget.grace.started"
	// EvSubscriptionHalted: the account is ending; Data "cause", "deleteAt" (BG-18).
	EvSubscriptionHalted = "budget.subscription.halted"
	// EvSubscriptionResumed: paid or carded again before deletion.
	EvSubscriptionResumed = "budget.subscription.resumed"
	// EvDeleting: a notice before deletion; Data "deleteAt", "daysLeft".
	EvDeleting = "budget.deleting"
	// EvDeleted: the host deletes the workspace's data now (its OnDelete handlers).
	EvDeleted = "budget.deleted"

	// EvChargeDue: the host charges the workspace's card now. Data "amount", "currency",
	// "reason": renewal, upgrade, conversion, addon, overage (a step) or overage_close (the
	// month's last), and "key", an idempotency key for the provider. A renewal that fails is
	// reported back with RenewalFailed (BG-17).
	EvChargeDue = "budget.charge.due"
	// EvInvoice: a month was closed; Data "invoice" (Invoice).
	EvInvoice = "budget.invoice"
	// EvChargePaid, EvChargeDeclined and EvChargeVoid are budget/collect's outcomes for a
	// charge: Data "amount", "currency", "reason", "key", and for a decline "code", "message"
	// and "retryAt" (empty when no retry is left). Hosts mail the billing contacts on them.
	EvChargePaid     = "budget.charge.paid"
	EvChargeDeclined = "budget.charge.declined"
	EvChargeVoid     = "budget.charge.void"
	// EvCancelled: the host deleted the workspace (Engine.Cancel); Data "from", the state it was
	// in. EvReinstated: the host restored it (Engine.Reinstate); Data "state", "cancelledAt".
	// Neither is a deletion: hosts that purge on EvDeleted leave these alone.
	EvCancelled  = "budget.cancelled"
	EvReinstated = "budget.reinstated"

	// EvWalletFunded: a payment came into the workspace's wallet (budget/wallet); Data "amount",
	// "currency", "available" (after it, less what is owed), "reference" and "converted".
	EvWalletFunded = "budget.wallet.funded"
	// EvWalletReminder: the workspace pays from its wallet, which holds less than next month's
	// budget; Data "need", "have", "short", "currency", "renews" and "daysLeft".
	EvWalletReminder = "budget.wallet.reminder"
	// EvTrialExtended: staff moved a trial's end; Data "trialEnds", "by", "reason".
	EvTrialExtended = "budget.trial.extended"

	// EvMovedToFree: a halted subscription went on a free band instead of being deleted
	// (Engine.MoveToFree); Data "from" (the band it had), "band" and "cause".
	EvMovedToFree = "budget.moved_to_free"
	// EvCurrency: a budget nobody had paid for moved to another currency (Engine.SetCurrency);
	// Data "from", "to" and "band" (the one it has now).
	EvCurrency = "budget.currency.changed"
)

// Charge reasons on EvChargeDue.
const (
	ChargeRenewal      = "renewal"
	ChargeUpgrade      = "upgrade"
	ChargeConversion   = "conversion"
	ChargeAddon        = "addon"
	ChargeOverage      = "overage"
	ChargeOverageClose = "overage_close"
)

// Event is something the host must record and act on.
type Event struct {
	Type      string         `json:"type"`
	Workspace string         `json:"workspace"`
	Product   string         `json:"product"`
	Budget    string         `json:"budget,omitempty"`
	At        time.Time      `json:"at"`
	Data      map[string]any `json:"data,omitempty"`
}
