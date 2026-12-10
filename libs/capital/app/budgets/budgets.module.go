package budgets

import "github.com/awesome-goose/goose/types"

type BudgetModule struct{}

func (m *BudgetModule) Imports() []types.Module { return []types.Module{ROUTES} }

func (m *BudgetModule) Exports() []any { return []any{&BudgetService{}} }

func (m *BudgetModule) Declarations() []any {
	return []any{&BudgetController{}, &BudgetService{}}
}
