package budgets

import (
	"context"
	"fmt"

	"github.com/awesome-goose/goose/types"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"github.com/thescaffold/gox-apps/libs/capital/budget/wallet"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"github.com/thescaffold/gox-packages/libs/core/response"
)

// A workspace's wallet (budget/wallet), for hosts that turn it on with SetWallet: what it holds
// and needs, POST /budget/wallet/fund to open a payment the browser makes with the provider, and
// POST /budget/wallet/confirm to credit what was paid.

var walletSvc *wallet.Service

// SetWallet turns the wallet routes on. The host also gives the engine wallet.Available
// (Engine(db).WithFunds) and the collector wallet.Pay (WithWallet).
func SetWallet(s *wallet.Service) {
	mu.Lock()
	defer mu.Unlock()
	walletSvc = s
}

func currentWallet() (*wallet.Service, error) {
	mu.Lock()
	defer mu.Unlock()
	if walletSvc == nil {
		return nil, fmt.Errorf("%w: wallets are not turned on here", ErrNotConfigured)
	}
	return walletSvc, nil
}

// WalletView is a wallet as the billing screen shows it. Amounts are in micro-units.
type WalletView struct {
	engine.WalletNeed
	Balance int64 `json:"balance"`
	// Fundable: a provider here takes the budget's currency into the wallet, at least Least.
	Fundable bool             `json:"fundable"`
	Least    int64            `json:"least,omitempty"`
	Entries  []wallet.Entry   `json:"entries"`
	Payments []wallet.Funding `json:"payments"` // on their way, or held for staff
}

type WalletFundDto struct {
	NTX     ntxctx.NTXContext `context:"ntx"`
	Product string            `json:"product"`
	Email   string            `json:"email"`
	// Amount is in micro-units of the budget's currency.
	Amount int64 `json:"amount"`
	// Resume: the browser can go on with a payment the server opened (Setup.AccessCode).
	Resume bool `json:"resume"`
}

type WalletConfirmDto struct {
	NTX       ntxctx.NTXContext `context:"ntx"`
	Product   string            `json:"product"`
	Reference string            `json:"reference"`
}

func (c *BudgetController) walletView(ctx context.Context, e *engine.Engine, w *wallet.Service, ws, prod string) (*WalletView, error) {
	need, err := e.WalletNeed(ctx, ws, prod)
	if err != nil {
		return nil, err
	}
	db, err := c.svc.DB()
	if err != nil {
		return nil, err
	}
	held, err := wallet.Get(ctx, db, ws, prod)
	if err != nil {
		return nil, err
	}
	v := &WalletView{WalletNeed: *need, Balance: held.Balance}
	v.Least, v.Fundable = w.Takes(need.Currency)
	if v.Entries, err = wallet.Entries(ctx, db, ws, prod, 50); err != nil {
		return nil, err
	}
	if v.Payments, err = w.Fundings(ctx, ws, prod); err != nil {
		return nil, err
	}
	return v, nil
}

// WalletShow → GET /budget/wallet.
func (c *BudgetController) WalletShow(dto *SummaryDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Read)
	if out != nil {
		return out
	}
	w, err := currentWallet()
	if err != nil {
		return fail(err)
	}
	v, err := c.walletView(ctx, e, w, dto.NTX.WorkspaceID, prod)
	if err != nil {
		return fail(err)
	}
	return response.Success(v, title, "ok", nil)
}

// WalletFund → POST /budget/wallet/fund.
func (c *BudgetController) WalletFund(dto *WalletFundDto) types.Output {
	ctx, _, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	w, err := currentWallet()
	if err != nil {
		return fail(err)
	}
	email := emailOf(ctx, dto.NTX, dto.Email)
	if email == "" {
		return fail(fmt.Errorf("%w: a billing email is needed", budget.ErrInvalid))
	}
	s, err := w.Start(ctx, dto.NTX.WorkspaceID, prod, dto.NTX.UserID, email, dto.Amount)
	if err != nil {
		return fail(err)
	}
	if dto.Resume {
		if err := w.Open(ctx, dto.NTX.WorkspaceID, dto.NTX.UserID, s); err != nil {
			return fail(err)
		}
	}
	return response.Success(s, title, "pay with the provider, then confirm", nil)
}

// WalletConfirm → POST /budget/wallet/confirm: the payment as it is now, and the wallet after it.
func (c *BudgetController) WalletConfirm(dto *WalletConfirmDto) types.Output {
	ctx, e, prod, out := c.begin(dto.NTX, dto.Product, Manage)
	if out != nil {
		return out
	}
	w, err := currentWallet()
	if err != nil {
		return fail(err)
	}
	f, err := w.Confirm(ctx, dto.NTX.WorkspaceID, dto.Reference)
	if err != nil {
		return fail(err)
	}
	v, err := c.walletView(ctx, e, w, dto.NTX.WorkspaceID, prod)
	if err != nil {
		return fail(err)
	}
	return response.Success(map[string]any{"payment": f, "wallet": v}, title, "ok", nil)
}
