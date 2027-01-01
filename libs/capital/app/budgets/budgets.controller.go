package budgets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"github.com/thescaffold/gox-apps/libs/capital/budget/wallet"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

const title = "budget"

type BudgetController struct {
	svc *BudgetService `inject:""`
}

// providerSilent answers for a payment provider that failed: people read what to do, and the
// provider's own words, which are about our request and not about them, go to the log.
func providerSilent(err error) types.Output {
	slog.Error("budget: a payment provider failed", "error", err.Error())
	return response.ErrorCode(title, "the payment company did not answer; try again in a few minutes", http.StatusServiceUnavailable, "provider_unavailable")
}

// fail turns an engine error into the response a caller can act on.
func fail(err error) types.Output {
	msg := err.Error()
	switch {
	case errors.Is(err, ErrNoWorkspace):
		return response.BadRequest(title, msg)
	case errors.Is(err, ErrStepUpTOTPRequired):
		return response.ErrorCode(title, msg, http.StatusForbidden, "step_up_totp_required")
	case errors.Is(err, ErrStepUpRequired):
		return response.ErrorCode(title, msg, http.StatusForbidden, "step_up_required")
	case errors.Is(err, ErrForbidden):
		return response.Forbidden(title, msg)
	case errors.Is(err, ErrNotConfigured):
		return response.ErrorCode(title, msg, http.StatusServiceUnavailable, "not_configured")
	case errors.Is(err, engine.ErrNoSubscription):
		return response.ErrorCode(title, msg, http.StatusNotFound, "no_subscription")
	case errors.Is(err, engine.ErrExists):
		return response.ErrorCode(title, msg, http.StatusConflict, "subscribed")
	case errors.Is(err, engine.ErrDeleted):
		return response.ErrorCode(title, msg, http.StatusGone, "deleted")
	case errors.Is(err, ErrCardDeclined):
		return response.ErrorCode(title, msg, http.StatusPaymentRequired, "card_declined")
	case errors.Is(err, ErrProviderUnavailable):
		return providerSilent(err)
	case errors.Is(err, engine.ErrFundsShort):
		return response.ErrorCode(title, msg, http.StatusPaymentRequired, "wallet_short")
	case errors.Is(err, wallet.ErrNoRail):
		return response.ErrorCode(title, msg, http.StatusServiceUnavailable, "not_configured")
	case errors.Is(err, wallet.ErrNoFunding):
		return response.ErrorCode(title, msg, http.StatusNotFound, "no_payment")
	case errors.Is(err, wallet.ErrAmount):
		return response.ErrorCode(title, msg, http.StatusBadRequest, "amount")
	case errors.Is(err, wallet.ErrUnavailable):
		return providerSilent(err)
	case errors.Is(err, engine.ErrCardRequired):
		return response.ErrorCode(title, msg, http.StatusPaymentRequired, "card_required")
	case errors.Is(err, engine.ErrBandTooSmall):
		return response.ErrorCode(title, msg, http.StatusConflict, "band_too_small")
	case errors.Is(err, engine.ErrSeatsTooFew):
		return response.ErrorCode(title, msg, http.StatusConflict, "seats_too_few")
	case errors.Is(err, engine.ErrNoSeats):
		return response.ErrorCode(title, msg, http.StatusBadRequest, "no_seats")
	case errors.Is(err, engine.ErrCurrency):
		return response.ErrorCode(title, msg, http.StatusBadRequest, "currency")
	case errors.Is(err, budget.ErrInvalid):
		return response.ErrorCode(title, msg, http.StatusBadRequest, "invalid")
	case errors.Is(err, budget.ErrState):
		return response.ErrorCode(title, msg, http.StatusConflict, "state")
	case errors.Is(err, engine.ErrUnknownProduct), errors.Is(err, engine.ErrUnknownItem),
		errors.Is(err, engine.ErrUnknownBand), errors.Is(err, engine.ErrNotOffered), errors.Is(err, budget.ErrNoPrice):
		return response.BadRequest(title, msg)
	}
	return response.InternalServerError(title, msg)
}

// begin resolves the product, checks the caller may do act, and returns the engine.
func (c *BudgetController) begin(ntx ntxctx.NTXContext, p string, act Action) (context.Context, *engine.Engine, string, types.Output) {
	ctx := context.Background()
	prod, err := product(p)
	if err != nil {
		return nil, nil, "", fail(err)
	}
	if err := authorize(ctx, ntx, prod, act); err != nil {
		return nil, nil, "", fail(err)
	}
	e, err := c.svc.Engine()
	if err != nil {
		return nil, nil, "", fail(err)
	}
	return ctx, e, prod, nil
}

// ---- public

// Catalog is the product's catalogue as customers see it.
func (c *BudgetController) Catalog(dto *CatalogDto) types.Output {
	prod, err := product(dto.Product)
	if err != nil {
		return fail(err)
	}
	e, err := c.svc.Engine()
	if err != nil {
		return fail(err)
	}
	cat, err := e.Catalog(prod)
	if err != nil {
		return fail(err)
	}
	return response.Success(Public(cat, clock()), title, "ok", nil)
}

// ---- the caller's workspace

func (c *BudgetController) Summary(dto *SummaryDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Read)
	if out != nil {
		return out
	}
	s, err := e.Get(ctx, dto.NTX.WorkspaceID, prod)
	if err != nil {
		return fail(err)
	}
	return response.Success(s, title, "ok", nil)
}

func (c *BudgetController) Invoices(dto *InvoicesDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Read)
	if out != nil {
		return out
	}
	inv, err := e.Invoices(ctx, dto.NTX.WorkspaceID, prod, dto.Limit)
	if err != nil {
		return fail(err)
	}
	return response.Success(inv, title, "ok", nil)
}

func (c *BudgetController) Check(dto *CheckDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Read)
	if out != nil {
		return out
	}
	d, err := e.Check(ctx, dto.NTX.WorkspaceID, prod, dto.SKU, dto.Qty)
	if err != nil {
		return fail(err)
	}
	return response.Success(d, title, "ok", nil)
}

func (c *BudgetController) Subscribe(dto *SubscribeDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	currency := dto.Currency
	if currency == "" && dto.NTX.Preference != nil {
		if v, ok := dto.NTX.Preference["currency"].(string); ok {
			currency = v
		}
	}
	sub, err := e.Subscribe(ctx, dto.NTX.WorkspaceID, prod, dto.Band, engine.Options{Currency: currency, Policy: budget.Policy(dto.Policy), Seats: dto.Seats})
	if err != nil {
		return fail(err)
	}
	return response.Created(sub, title, "subscribed")
}

// SetCurrency moves a budget nobody has paid for yet to another currency (engine.SetCurrency).
func (c *BudgetController) SetCurrency(dto *CurrencyDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := e.SetCurrency(ctx, dto.NTX.WorkspaceID, prod, dto.Currency); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "currency changed")
}

func (c *BudgetController) Upgrade(dto *BandDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := e.Upgrade(ctx, dto.NTX.WorkspaceID, prod, dto.Band); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "upgraded")
}

func (c *BudgetController) Downgrade(dto *BandDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := e.Downgrade(ctx, dto.NTX.WorkspaceID, prod, dto.Band); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "downgrade at renewal")
}

// Change moves to a band and a seat limit together (engine.Change): what is bigger starts now,
// what is smaller at renewal.
func (c *BudgetController) Change(dto *ChangeDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := e.Change(ctx, dto.NTX.WorkspaceID, prod, dto.Band, dto.Seats); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "changed")
}

func (c *BudgetController) SetPolicy(dto *PolicyDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := e.SetPolicy(ctx, dto.NTX.WorkspaceID, prod, dto.Budget, budget.Policy(dto.Policy), dto.Thresholds); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "policy set")
}

func (c *BudgetController) AddonOn(dto *BandDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := e.AddonOn(ctx, dto.NTX.WorkspaceID, prod, dto.Band); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "add-on on")
}

// Hold turns a pack on (qty, e.g. the seats for a per-seat pack) or off (0).
func (c *BudgetController) Hold(dto *HoldDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	key := fmt.Sprintf("hold:%s:%s:%d:%d", dto.NTX.WorkspaceID, dto.SKU, dto.Qty, clock().UnixNano())
	if err := e.Hold(ctx, dto.NTX.WorkspaceID, prod, dto.SKU, budget.Units(float64(dto.Qty)), key); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "held")
}

func (c *BudgetController) AddonOff(dto *AddonOffDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := e.AddonOff(ctx, dto.NTX.WorkspaceID, prod, dto.Budget); err != nil {
		return fail(err)
	}
	return c.summary(ctx, e, dto.NTX.WorkspaceID, prod, "add-on off")
}

func (c *BudgetController) summary(ctx context.Context, e *engine.Engine, ws, prod, msg string) types.Output {
	s, err := e.Get(ctx, ws, prod)
	if err != nil {
		return fail(err)
	}
	return response.Success(s, title, msg, nil)
}

// ---- staff

// StaffCatalog is the catalogue with costs, fees, margins and hidden bands.
func (c *BudgetController) StaffCatalog(dto *CatalogDto) types.Output {
	prod, err := product(dto.Product)
	if err != nil {
		return fail(err)
	}
	e, err := c.svc.Engine()
	if err != nil {
		return fail(err)
	}
	cat, err := e.Catalog(prod)
	if err != nil {
		return fail(err)
	}
	return response.Success(Staff(cat), title, "ok", nil)
}

// Workspace is any workspace's summary, for support.
func (c *BudgetController) Workspace(dto *WorkspaceDto) types.Output {
	prod, err := product(dto.Product)
	if err != nil {
		return fail(err)
	}
	e, err := c.svc.Engine()
	if err != nil {
		return fail(err)
	}
	return c.summary(context.Background(), e, dto.Workspace, prod, "ok")
}

// ---- internal: products' services

// usage resolves an internal call's product and engine.
func (c *BudgetController) usage(dto *UsageDto) (context.Context, *engine.Engine, string, types.Output) {
	if dto.Workspace == "" {
		return nil, nil, "", fail(ErrNoWorkspace)
	}
	prod, err := product(dto.Product)
	if err != nil {
		return nil, nil, "", fail(err)
	}
	e, err := c.svc.Engine()
	if err != nil {
		return nil, nil, "", fail(err)
	}
	return context.Background(), e, prod, nil
}

func (c *BudgetController) done(err error) types.Output {
	if err != nil {
		return fail(err)
	}
	return response.Success(nil, title, "ok", nil)
}

func (c *BudgetController) Record(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	return c.done(e.Record(ctx, dto.Workspace, prod, dto.SKU, dto.Qty, dto.Key))
}

func (c *BudgetController) Reserve(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	return c.done(e.Reserve(ctx, dto.Workspace, prod, dto.SKU, dto.Qty, dto.Key))
}

func (c *BudgetController) Release(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	return c.done(e.Release(ctx, dto.Workspace, prod, dto.SKU, dto.Qty))
}

func (c *BudgetController) Start(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	return c.done(e.Start(ctx, dto.Workspace, prod, dto.Entity, dto.SKU, dto.Qty))
}

func (c *BudgetController) Stop(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	return c.done(e.Stop(ctx, dto.Workspace, prod, dto.Entity))
}

func (c *BudgetController) InternalCheck(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	d, err := e.Check(ctx, dto.Workspace, prod, dto.SKU, dto.Qty)
	if err != nil {
		return fail(err)
	}
	return response.Success(d, title, "ok", nil)
}

// Card: the workspace added a card (the payment flow calls this). A trial converts, and with a
// collector the workspace's unpaid charges are tried again now.
func (c *BudgetController) Card(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	if err := e.AddCard(ctx, dto.Workspace, prod); err != nil {
		return fail(err)
	}
	if col := currentCollector(); col != nil {
		if _, err := col.Retry(ctx, dto.Workspace); err != nil {
			return fail(err)
		}
	}
	return c.done(nil)
}

// Collect charges what is due; a cron job calls it every minute or so.
func (c *BudgetController) Collect(dto *TickDto) types.Output {
	col := currentCollector()
	if col == nil {
		return fail(fmt.Errorf("%w: no collector (budgets.SetCollector)", ErrNotConfigured))
	}
	res, err := col.Run(context.Background(), 50)
	if err != nil {
		return response.InternalServerError(title, err.Error())
	}
	if db, err := c.svc.DB(); err == nil {
		_, _ = RetryRefunds(context.Background(), db, 20) // what card checks took and could not give back at the time
	}
	return response.Success(res, title, "ok", nil)
}

// Charges are the caller's workspace's charges and what became of them.
func (c *BudgetController) Charges(dto *InvoicesDto) types.Output {
	ctx, _, prod, out := c.begin(dto.NTX, dto.Product, Read)
	if out != nil {
		return out
	}
	col := currentCollector()
	if col == nil {
		return fail(fmt.Errorf("%w: no collector (budgets.SetCollector)", ErrNotConfigured))
	}
	ch, err := col.Charges(ctx, dto.NTX.WorkspaceID, prod, dto.Limit)
	if err != nil {
		return fail(err)
	}
	return response.Success(ch, title, "ok", nil)
}

// RenewalFailed: the month's charge was declined; grace starts.
func (c *BudgetController) RenewalFailed(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	return c.done(e.RenewalFailed(ctx, dto.Workspace, prod))
}

// Paid: an outstanding charge was paid; a halted or grace workspace resumes.
func (c *BudgetController) Paid(dto *UsageDto) types.Output {
	ctx, e, prod, out := c.usage(dto)
	if out != nil {
		return out
	}
	return c.done(e.Paid(ctx, dto.Workspace, prod))
}

// Tick moves every subscription along; a cron job calls it every few minutes.
func (c *BudgetController) Tick(dto *TickDto) types.Output {
	e, err := c.svc.Engine()
	if err != nil {
		return fail(err)
	}
	return c.done(e.Tick(context.Background()))
}

// ---- the workspace's card

// CardShow is the caller's workspace's card; null when it has none.
func (c *BudgetController) CardShow(dto *SummaryDto) types.Output {
	ctx, _, _, out := c.begin(dto.NTX, dto.Product, Read)
	if out != nil {
		return out
	}
	db, err := c.svc.DB()
	if err != nil {
		return fail(err)
	}
	card, err := ShowCard(ctx, db, dto.NTX.WorkspaceID)
	if err != nil {
		return fail(err)
	}
	return response.Success(card, title, "ok", nil)
}

// CardStart opens a card check that keeps no money; the browser finishes it with the provider.
// Saving a card changes how the workspace pays, so the host's step-up check runs first.
func (c *BudgetController) CardStart(dto *CardStartDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if err := steppedUp(ctx, dto.NTX, dto.StepUp); err != nil {
		if errors.Is(err, ErrStepUpRequired) || errors.Is(err, ErrStepUpTOTPRequired) {
			return fail(err)
		}
		return response.ErrorCode(title, "could not check who you are: "+err.Error(), http.StatusServiceUnavailable, "step_up_unavailable")
	}
	db, err := c.svc.DB()
	if err != nil {
		return fail(err)
	}
	setup, err := StartCard(ctx, db, e, dto.NTX, prod, *dto)
	if err != nil {
		return fail(err)
	}
	return response.Created(setup, title, "card check opened")
}

// CardConfirm saves the card the check confirmed: a trial converts and unpaid charges are tried
// again.
func (c *BudgetController) CardConfirm(dto *CardConfirmDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	if dto.Reference == "" {
		return fail(fmt.Errorf("%w: reference is required", budget.ErrInvalid))
	}
	db, err := c.svc.DB()
	if err != nil {
		return fail(err)
	}
	card, err := ConfirmCard(ctx, db, e, dto.NTX, prod, dto.Reference)
	if err != nil {
		return fail(err)
	}
	return response.Success(card, title, "card saved", nil)
}
