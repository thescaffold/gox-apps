package budgets

import ntxctx "github.com/thescaffold/gox-packages/libs/core/context"

// Quantities are in micro-units: 1000000 is one email, one hour, one seat.

type CatalogDto struct {
	Product string `query:"product" form:"product"`
}

type SummaryDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `query:"product" form:"product"`
}

type InvoicesDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `query:"product" form:"product"`
	Limit   int               `query:"limit" form:"limit"`
}

type CheckDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `json:"product"`
	SKU     string            `json:"sku"`
	Qty     int64             `json:"qty"`
}

type SubscribeDto struct {
	NTX      ntxctx.NTXContext `context:"ntx"`
	Product  string            `json:"product"`
	Band     string            `json:"band"`
	Currency string            `json:"currency"`
	Policy   string            `json:"policy"`
	// Seats is the seat limit picked (0: none), for a product that sells seats.
	Seats int `json:"seats"`
}

// ChangeDto moves to a band (a composed key for a budget of any amount) and a seat limit together;
// "" keeps the band and 0 the seats.
type ChangeDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `json:"product"`
	Band    string            `json:"band"`
	Seats   int               `json:"seats"`
}

type BandDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `json:"product"`
	Band    string            `json:"band"`
}

type PolicyDto struct {
	NTX        ntxctx.NTXContext `context:"ntx"`
	Product    string            `json:"product"`
	Budget     string            `json:"budget"`
	Policy     string            `json:"policy"`
	Thresholds []int             `json:"thresholds"`
}

// CurrencyDto moves the budget to Currency ("NGN").
type CurrencyDto struct {
	NTX      ntxctx.NTXContext `context:"ntx"`
	Product  string            `json:"product"`
	Currency string            `json:"currency"`
}

// HoldDto sets what the workspace holds of a reserved item (a pack), in whole units.
type HoldDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `json:"product"`
	SKU     string            `json:"sku"`
	Qty     int64             `json:"qty"`
}

type AddonOffDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `query:"product" form:"product"`
	Budget  string            `param:"budget"`
}

type WorkspaceDto struct {
	Workspace string `param:"workspace"`
	Product   string `query:"product" form:"product"`
}

// UsageDto is an internal call from a product's service: it names the workspace.
type UsageDto struct {
	Workspace string `json:"workspace"`
	Product   string `json:"product"`
	SKU       string `json:"sku"`
	Entity    string `json:"entity"`
	Qty       int64  `json:"qty"`
	Key       string `json:"key"`
}

type TickDto struct{}

// CardStartDto opens a card check. Currency is for a workspace not subscribed yet (its band's
// otherwise); Email is the billing email (the caller's otherwise); StepUp is the token the host's
// step-up check asks for (SetStepUp).
type CardStartDto struct {
	NTX      ntxctx.NTXContext `context:"ntx"`
	StepUp   string            `header:"X-Step-Up" json:"-"`
	Product  string            `json:"product"`
	Currency string            `json:"currency"`
	Email    string            `json:"email"`
	Name     string            `json:"name"`
	// Resume: the browser can go on with a check the server opened (CardSetup.AccessCode).
	Resume bool `json:"resume"`
}

// CardConfirmDto finishes the card check of Reference.
type CardConfirmDto struct {
	NTX       ntxctx.NTXContext `context:"ntx"`
	Product   string            `json:"product"`
	Reference string            `json:"reference"`
}
