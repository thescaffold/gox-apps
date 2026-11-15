package payment

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/google/uuid"
	capitalaccount "github.com/thescaffold/gox-apps/libs/capital/app/account"
	capitalpaymentlog "github.com/thescaffold/gox-apps/libs/capital/app/paymentlog"
	capitalplan "github.com/thescaffold/gox-apps/libs/capital/app/plan"
	capitalprovider "github.com/thescaffold/gox-apps/libs/capital/app/provider"
	capitaltransaction "github.com/thescaffold/gox-apps/libs/capital/app/transaction"
	capitalwallet "github.com/thescaffold/gox-apps/libs/capital/app/wallet"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// The charge leg tries the plan owner's cards in turn. A decline moves on to the next card; an
// answer that settles nothing (a *ProviderError: the first card may have been charged) stops.
// Needs CAPITAL_TEST_DB_URL (a scratch Postgres database; capital's migrations run on it).

type scripted struct {
	mu    sync.Mutex
	tried []string
	by    map[string]func() (*ProviderResponse, error) // by card token
}

func (p *scripted) Name() string { return "scripted" }
func (p *scripted) Init(_, _, _, _, _, _ string, _ float64, _ string) (map[string]any, error) {
	return nil, nil
}
func (p *scripted) Verify(_, _, _, _ string, _ float64, _ string) (*ProviderResponse, error) {
	return nil, nil
}
func (p *scripted) Charge(row *capitalprovider.Provider, _, _, _, _ string, _ float64, _ string) (*ProviderResponse, error) {
	p.mu.Lock()
	p.tried = append(p.tried, *row.Token)
	p.mu.Unlock()
	return p.by[*row.Token]()
}

func chargeFixture(t *testing.T) *PaymentService {
	t.Helper()
	dsn := os.Getenv("CAPITAL_TEST_DB_URL")
	if dsn == "" {
		t.Skip("CAPITAL_TEST_DB_URL not set; skipping integration test")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(2)
	t.Cleanup(func() { _ = sqlDB.Close() })
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	for _, m := range []sql.Migration{&migrations.CreateCapitalAccounts{}, &migrations.CreateCapitalProviders{}, &migrations.CreateCapitalPaymentLogs{}, &migrations.CreateCapitalTransactions{}} {
		if err := m.Run(q); err != nil {
			t.Fatalf("migrate %T: %v", m, err)
		}
	}
	accounts := &capitalaccount.AccountEntity{Entity: (&sql.Entity[capitalaccount.Account]{}).With(q)}
	transactions := &capitaltransaction.TransactionEntity{Entity: (&sql.Entity[capitaltransaction.Transaction]{}).With(q)}
	s := &PaymentService{
		providerEntity:   &capitalprovider.ProviderEntity{Entity: (&sql.Entity[capitalprovider.Provider]{}).With(q)},
		paymentLogEntity: &capitalpaymentlog.PaymentLogEntity{Entity: (&sql.Entity[capitalpaymentlog.PaymentLog]{}).With(q)},
		walletService:    capitalwallet.NewWalletServiceForTest(accounts, transactions),
	}
	accounts.OnRegister()
	transactions.OnRegister()
	s.providerEntity.OnRegister()
	s.paymentLogEntity.OnRegister()
	return s
}

// twoCards saves cards "first" (primary) and "second" for a new plan owner.
func twoCards(t *testing.T, s *PaymentService) *capitalplan.Plan {
	t.Helper()
	plan := &capitalplan.Plan{UserId: "u-" + uuid.NewString()[:8], ClientId: "c", WorkspaceId: "w"}
	acct, err := s.walletService.Init(plan.UserId, plan.ClientId, plan.WorkspaceId, "usd", "default", "default")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tok     string
		primary bool
	}{{"first", true}, {"second", false}} {
		accID, tok, primary, email := acct.Id, c.tok, c.primary, "o@example.test"
		if err := s.providerEntity.Insert(&capitalprovider.Provider{AccountId: &accID, Name: "scripted", Type: "card", Token: &tok, Email: &email, Primary: &primary, Currency: "usd", Country: "US"}); err != nil {
			t.Fatal(err)
		}
	}
	return plan
}

func TestChargeLegMovesOnAfterADeclineOnly(t *testing.T) {
	s := chargeFixture(t)
	paid := func() (*ProviderResponse, error) { return &ProviderResponse{Status: true}, nil }
	for _, c := range []struct {
		name      string
		first     func() (*ProviderResponse, error)
		wantPaid  bool
		wantTried []string
	}{
		{"the first card pays", paid, true, []string{"first"}},
		{"a decline tries the next card", func() (*ProviderResponse, error) {
			return &ProviderResponse{Status: false, Message: "Your card has insufficient funds.", Code: "insufficient_funds"}, nil
		}, true, []string{"first", "second"}},
		{"no answer stops: the first card may have been charged", func() (*ProviderResponse, error) {
			return nil, &ProviderError{Provider: "scripted", Op: "charge", Err: errors.New("timeout")}
		}, false, []string{"first"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := twoCards(t, s)
			p := &scripted{by: map[string]func() (*ProviderResponse, error){"first": c.first, "second": paid}}
			s.RegisterProvider(p)
			pay := &Payment{Reference: "ref-" + uuid.NewString()[:8]}
			pay.Id = uuid.NewString()
			if got := s.chargeLeg(plan, pay, time.Time{}, time.Time{}, 500, "usd", ""); got != c.wantPaid {
				t.Fatalf("paid %v, want %v", got, c.wantPaid)
			}
			if len(p.tried) != len(c.wantTried) || p.tried[0] != c.wantTried[0] || (len(c.wantTried) > 1 && p.tried[1] != c.wantTried[1]) {
				t.Fatalf("tried %v, want %v", p.tried, c.wantTried)
			}
		})
	}
}
