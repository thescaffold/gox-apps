package budget

import "context"

// Meter is what a product's services call to charge usage against a workspace's budget. The
// engine (budget/engine) implements it in the process that holds the database; the client
// (budget/client) implements it over capital's internal routes for every other service.
// Quantities are in micro-units (Units(1) is one email, one hour, one GB-month).
type Meter interface {
	// Record charges counted usage. A repeated key is ignored, so a retry never charges twice.
	Record(ctx context.Context, ws, product, sku string, qty int64, key string) error
	// Reserve charges a month-start item (a seat, a pack) for the rest of the month; Release
	// gives back what is no longer held from the next month on.
	Reserve(ctx context.Context, ws, product, sku string, qty int64, key string) error
	Release(ctx context.Context, ws, product, sku string, qty int64) error
	// Start and Stop run an hourly item (an app, a database) for entity.
	Start(ctx context.Context, ws, product, entity, sku string, qty int64) error
	Stop(ctx context.Context, ws, product, entity string) error
	// Check says whether qty more of sku fits before it is created, and warns when it would
	// use up the budget before the month ends.
	Check(ctx context.Context, ws, product, sku string, qty int64) (Decision, error)
}
