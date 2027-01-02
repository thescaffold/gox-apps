package app

import (
	"github.com/awesome-goose/goose/modules/router"
	"github.com/awesome-goose/goose/modules/sql"
	"github.com/awesome-goose/goose/types"
	capitalaccount "github.com/thescaffold/gox-apps/libs/capital/app/account"
	capitalbudgets "github.com/thescaffold/gox-apps/libs/capital/app/budgets"
	capitalpayment "github.com/thescaffold/gox-apps/libs/capital/app/payment"
	capitalpaymentlog "github.com/thescaffold/gox-apps/libs/capital/app/paymentlog"
	capitalplan "github.com/thescaffold/gox-apps/libs/capital/app/plan"
	capitalplantype "github.com/thescaffold/gox-apps/libs/capital/app/plantype"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	capitalrate "github.com/thescaffold/gox-apps/libs/capital/app/rate"
	capitaltransaction "github.com/thescaffold/gox-apps/libs/capital/app/transaction"
	capitalusage "github.com/thescaffold/gox-apps/libs/capital/app/usage"
	capitalvoucher "github.com/thescaffold/gox-apps/libs/capital/app/voucher"
	capitalvouchertype "github.com/thescaffold/gox-apps/libs/capital/app/vouchertype"
	capitalwallet "github.com/thescaffold/gox-apps/libs/capital/app/wallet"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	flagsapp "github.com/thescaffold/gox-apps/libs/flags/app/flag"
	queueapp "github.com/thescaffold/gox-apps/libs/queue/app"
	"github.com/thescaffold/gox-packages/libs/core/module"
)

var Migrations = []sql.Migration{
	&migrations.CreateCapitalAccounts{},
	&migrations.CreateCapitalProviders{},
	&migrations.CreateCapitalRates{},
	&migrations.CreateCapitalPlanTypes{},
	&migrations.CreateCapitalPlans{},
	&migrations.CreateCapitalPayments{},
	&migrations.CreateCapitalPaymentLogs{},
	&migrations.CreateCapitalTransactions{},
	&migrations.CreateCapitalUsages{},
	&migrations.CreateCapitalVoucherTypes{},
	&migrations.CreateCapitalVouchers{},
	&migrations.CreateCapitalBudgets{},
	&migrations.AddCapitalBudgetCharges{},
	&migrations.AddCapitalBudgetCardChecks{},
	&migrations.AddCapitalBudgetWallets{},
	&migrations.AddCapitalVoucherCodes{},
}

type AppModule struct{}

func (m *AppModule) Imports() []types.Module {
	return []types.Module{
		// TranslationPaths mirror TS index.ts `paths = [translations/en/ntx/apps/${name}.yaml]`;
		// CoreModule.Boot pre-loads them so translate() resolves real strings.
		module.New(module.CoreConfig{
			TranslationPaths: Paths,
		}),
		sql.Child(&sql.Config{Migrations: Migrations}),
		&capitalaccount.AccountModule{},
		&capitalprovider.ProviderModule{},
		&capitalrate.RateModule{},
		&capitalplantype.PlanTypeModule{},
		&capitalplan.PlanModule{},
		&capitalpayment.PaymentModule{},
		&capitalpaymentlog.PaymentLogModule{},
		&capitaltransaction.TransactionModule{},
		&capitalusage.UsageModule{},
		&capitalvouchertype.VoucherTypeModule{},
		&capitalvoucher.VoucherModule{},
		&capitalwallet.WalletModule{},
		&capitalbudgets.BudgetModule{},
		// Services only: importing the module whole would also serve the queue's
		// API (GET / -> Pop, queue/job/log CRUD) under this app's prefix.
		router.Silent(&queueapp.AppModule{}),
		// Services only (FlagService): importing it whole served the flags app's flag CRUD under this
		// app's prefix as /apps/capital/flag (PLAN U26).
		router.Silent(&flagsapp.FlagModule{}),
		ROUTES,
	}
}

func (m *AppModule) Exports() []any { return []any{&AppService{}} }

func (m *AppModule) Declarations() []any {
	// Until the container has run, capitalAppSvc is this svc; AppService.OnRegister
	// then replaces it with the instance the container injected (svc itself
	// may never be: the container can fill this slot with the AppService it
	// already made for AppController's field — PLAN U18). A later call must
	// not put an uninjected one back.
	svc := &AppService{}
	if capitalAppSvc == nil {
		capitalAppSvc = svc
	}
	return []any{&AppController{}, svc}
}
