package budgets

import (
	"github.com/awesome-goose/goose/modules/router"
	coreauth "github.com/thescaffold/gox-packages/libs/core/auth"
)

// ROUTES:
//
//	GET    /budget/catalog                      Catalog        public (prices only)
//	GET    /budget                              Summary        caller
//	GET    /budget/invoices                     Invoices       caller
//	GET    /budget/charges                      Charges        caller (needs SetCollector)
//	GET    /budget/card                         CardShow       caller
//	POST   /budget/card/start                   CardStart      caller (Manage; needs SetCardProviders; X-Step-Up when SetStepUp)
//	POST   /budget/card/confirm                 CardConfirm    caller (Manage)
//	GET    /budget/wallet                       WalletShow     caller (needs SetWallet)
//	POST   /budget/wallet/fund                  WalletFund     caller (Manage): opens a payment
//	POST   /budget/wallet/confirm               WalletConfirm  caller (Manage): credits what was paid
//	POST   /budget/check                        Check          caller
//	POST   /budget/subscribe                    Subscribe      caller (Manage)
//	POST   /budget/upgrade                      Upgrade        caller (Manage)
//	POST   /budget/downgrade                    Downgrade      caller (Manage)
//	POST   /budget/change                       Change         caller (Manage): band and seats together
//	PUT    /budget/currency                     SetCurrency    caller (Manage): a trial or a free band, nothing paid yet
//	PUT    /budget/policy                       SetPolicy      caller (Manage)
//	POST   /budget/addons                       AddonOn        caller (Manage)
//	DELETE /budget/addons/:budget               AddonOff       caller (Manage)
//	GET    /budget/admin/catalog                StaffCatalog   admin (costs and margins)
//	GET    /budget/admin/workspaces/:workspace  Workspace      admin
//	POST   /budget/internal/{record,reserve,release,start,stop,check,card,renewal-failed,paid,tick,collect}  internal
//
// Caller routes act on the token's workspace; Manage routes also need the host's authorizer
// (SetAuthorizer). Internal routes name the workspace in the body, so only another service
// (signed with HMAC_KEY) or a platform admin may call them.
var ROUTES = router.ForRoutes(
	router.Get("/budget/catalog", []any{BudgetController{}, "Catalog"}),
	router.Get("/budget/invoices", []any{BudgetController{}, "Invoices"}, coreauth.Caller()...),
	router.Get("/budget/charges", []any{BudgetController{}, "Charges"}, coreauth.Caller()...),
	router.Get("/budget/card", []any{BudgetController{}, "CardShow"}, coreauth.Caller()...),
	router.Post("/budget/card/start", []any{BudgetController{}, "CardStart"}, coreauth.Caller()...),
	router.Post("/budget/card/confirm", []any{BudgetController{}, "CardConfirm"}, coreauth.Caller()...),
	router.Get("/budget/wallet", []any{BudgetController{}, "WalletShow"}, coreauth.Caller()...),
	router.Post("/budget/wallet/fund", []any{BudgetController{}, "WalletFund"}, coreauth.Caller()...),
	router.Post("/budget/wallet/confirm", []any{BudgetController{}, "WalletConfirm"}, coreauth.Caller()...),
	router.Get("/budget/admin/catalog", []any{BudgetController{}, "StaffCatalog"}, coreauth.Admin()...),
	router.Get("/budget/admin/workspaces/:workspace", []any{BudgetController{}, "Workspace"}, coreauth.Admin()...),
	router.Get("/budget", []any{BudgetController{}, "Summary"}, coreauth.Caller()...),
	router.Post("/budget/check", []any{BudgetController{}, "Check"}, coreauth.Caller()...),
	router.Post("/budget/subscribe", []any{BudgetController{}, "Subscribe"}, coreauth.Caller()...),
	router.Post("/budget/upgrade", []any{BudgetController{}, "Upgrade"}, coreauth.Caller()...),
	router.Post("/budget/downgrade", []any{BudgetController{}, "Downgrade"}, coreauth.Caller()...),
	router.Post("/budget/change", []any{BudgetController{}, "Change"}, coreauth.Caller()...),
	router.Put("/budget/currency", []any{BudgetController{}, "SetCurrency"}, coreauth.Caller()...),
	router.Put("/budget/policy", []any{BudgetController{}, "SetPolicy"}, coreauth.Caller()...),
	router.Post("/budget/addons", []any{BudgetController{}, "AddonOn"}, coreauth.Caller()...),
	router.Delete("/budget/addons/:budget", []any{BudgetController{}, "AddonOff"}, coreauth.Caller()...),
	router.Put("/budget/holds", []any{BudgetController{}, "Hold"}, coreauth.Caller()...),
	router.Post("/budget/internal/record", []any{BudgetController{}, "Record"}, coreauth.Internal()...),
	router.Post("/budget/internal/reserve", []any{BudgetController{}, "Reserve"}, coreauth.Internal()...),
	router.Post("/budget/internal/release", []any{BudgetController{}, "Release"}, coreauth.Internal()...),
	router.Post("/budget/internal/start", []any{BudgetController{}, "Start"}, coreauth.Internal()...),
	router.Post("/budget/internal/stop", []any{BudgetController{}, "Stop"}, coreauth.Internal()...),
	router.Post("/budget/internal/check", []any{BudgetController{}, "InternalCheck"}, coreauth.Internal()...),
	router.Post("/budget/internal/card", []any{BudgetController{}, "Card"}, coreauth.Internal()...),
	router.Post("/budget/internal/renewal-failed", []any{BudgetController{}, "RenewalFailed"}, coreauth.Internal()...),
	router.Post("/budget/internal/paid", []any{BudgetController{}, "Paid"}, coreauth.Internal()...),
	router.Post("/budget/internal/tick", []any{BudgetController{}, "Tick"}, coreauth.Internal()...),
	router.Post("/budget/internal/collect", []any{BudgetController{}, "Collect"}, coreauth.Internal()...),
)
