package budgets

import (
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	"gorm.io/gorm"
)

// BudgetService hands the controller the engine over the app's database.
type BudgetService struct {
	db *sql.Db `inject:""`

	// gorm is set by tests in place of db.
	gorm *gorm.DB
}

// Engine is the engine over the app's database.
func (s *BudgetService) Engine() (*engine.Engine, error) {
	if s.gorm != nil {
		return Engine(s.gorm)
	}
	if s.db == nil || s.db.DB == nil {
		return nil, ErrNotConfigured
	}
	return Engine(s.db.DB)
}

// DB is the app's database.
func (s *BudgetService) DB() (*gorm.DB, error) {
	if s.gorm != nil {
		return s.gorm, nil
	}
	if s.db == nil || s.db.DB == nil {
		return nil, ErrNotConfigured
	}
	return s.db.DB, nil
}

// Public is product's catalogue as customers see it: the items sold now and the bands on
// offer. Costs, fees and margins never leave the server (their JSON tags are "-").
func Public(c *budget.Catalog, now time.Time) *budget.Catalog {
	out := *c
	out.Items = nil
	for _, it := range c.Items {
		if (it.From.IsZero() || !now.Before(it.From)) && (it.To.IsZero() || now.Before(it.To)) {
			out.Items = append(out.Items, it)
		}
	}
	out.Bands = nil
	for _, b := range c.Bands {
		if !b.Hidden {
			out.Bands = append(out.Bands, b)
		}
	}
	return &out
}

// StaffItem is an item with what it costs us: staff only.
type StaffItem struct {
	budget.Item
	Cost      int64 `json:"cost"`
	FeeBP     int   `json:"feeBP"`
	MarginBP  int   `json:"marginBP"`
	BreakEven int64 `json:"breakEven"`
	// ActualBP is the margin the price really earns after the fee allowance, in basis points:
	// (price − break-even) ÷ price.
	ActualBP  int  `json:"actualBP"`
	AllowLoss bool `json:"allowLoss,omitempty"`
}

// StaffCatalog is the whole catalogue, hidden bands and old versions included, with costs.
type StaffCatalog struct {
	Product        string           `json:"product"`
	Currency       string           `json:"currency"`
	Items          []StaffItem      `json:"items"`
	Bands          []budget.Band    `json:"bands"`
	TrialCap       int64            `json:"trialCap,omitempty"`
	TrialCapPrices map[string]int64 `json:"trialCapPrices,omitempty"`
	TrialGroupCaps map[string]int64 `json:"trialGroupCaps,omitempty"`
}

// Staff is c with costs, fees and margins.
func Staff(c *budget.Catalog) *StaffCatalog {
	out := &StaffCatalog{Product: c.Product, Currency: c.Currency, Bands: c.Bands, TrialCap: c.TrialCap,
		TrialCapPrices: c.TrialCapPrices, TrialGroupCaps: c.TrialGroupCaps}
	for _, it := range c.Items {
		be := it.BreakEven()
		actual := 0
		if it.Price > 0 {
			actual = int((it.Price - be) * 10_000 / it.Price)
		}
		out.Items = append(out.Items, StaffItem{Item: it, Cost: it.Cost, FeeBP: it.FeeBP, MarginBP: it.MarginBP,
			BreakEven: be, ActualBP: actual, AllowLoss: it.AllowLoss})
	}
	return out
}
