// Package budgets serves capital's budget engine (budget/engine) over HTTP: the public
// catalogue, a workspace's billing screen and its changes (caller), the staff view of costs and
// margins (admin), and the hooks products' services call to charge usage (internal).
//
// The host registers its catalogues before it boots (Register) and says who may change a
// workspace's billing (SetAuthorizer). Until it does, nobody may: billing changes cost money,
// and only the product knows its owners and admins.
package budgets

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
	"github.com/thescaffold/gox-apps/libs/capital/budget/collect"
	"github.com/thescaffold/gox-apps/libs/capital/budget/engine"
	ntxctx "github.com/thescaffold/gox-packages/libs/core/context"
	"gorm.io/gorm"
)

// Action is what a caller wants to do with their workspace's billing.
type Action string

const (
	// Read is the billing screen: the summary, invoices and checks.
	Read Action = "read"
	// Manage changes what the workspace pays: subscribing, upgrading, downgrading, the
	// overage policy and add-ons.
	Manage Action = "manage"
)

// Authorizer says whether caller may do act on product's billing for caller.WorkspaceID; a
// non-nil error refuses it (shown to the caller).
type Authorizer func(ctx context.Context, caller ntxctx.NTXContext, product string, act Action) error

var (
	// ErrNotConfigured: the host registered no catalogue.
	ErrNotConfigured = errors.New("budget: no catalogue is registered")
	// ErrForbidden: the authorizer refused, or none is set for a billing change.
	ErrForbidden = errors.New("budget: not allowed")
	// ErrNoWorkspace: the caller's token names no workspace.
	ErrNoWorkspace = errors.New("budget: no workspace")
	// ErrStepUpRequired: the host's step-up check wants the caller to confirm it is them first
	// (a fresh code, sent back in the X-Step-Up header).
	ErrStepUpRequired = errors.New("budget: confirm it is you first")
	// ErrStepUpTOTPRequired: as ErrStepUpRequired, with an authenticator app's code.
	ErrStepUpTOTPRequired = errors.New("budget: confirm it is you with your authenticator app first")
)

// StepUp checks the step-up token a caller sent (the X-Step-Up header, "" when none) before a
// change to how the workspace pays: nil lets it through; ErrStepUpRequired or
// ErrStepUpTOTPRequired (wrapped or not) asks the caller to confirm it is them; any other error
// refuses it as unavailable.
type StepUp func(ctx context.Context, caller ntxctx.NTXContext, token string) error

var (
	mu         sync.Mutex
	catalogs   = map[string]*budget.Catalog{}
	authorizer Authorizer
	stepUp     StepUp
	members    engine.Members
	publisher  engine.Publisher
	collector  *collect.Collector
	clock      = time.Now
	built      *engine.Engine
	builtOn    *gorm.DB
)

// Register adds (or replaces) product catalogues. Each is validated: a price below break-even
// without AllowLoss is refused.
func Register(cats ...*budget.Catalog) error {
	for _, c := range cats {
		if c == nil {
			return errors.New("budget: nil catalogue")
		}
		if err := c.Validate(); err != nil {
			return fmt.Errorf("%s: %w", c.Product, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, c := range cats {
		catalogs[c.Product] = c
	}
	built = nil
	return nil
}

// SetAuthorizer sets who may read and change a workspace's billing. With none, any caller may
// read their own workspace's billing and nobody may change it.
func SetAuthorizer(a Authorizer) {
	mu.Lock()
	defer mu.Unlock()
	authorizer = a
}

// SetStepUp sets the host's step-up check, asked before a card is saved or replaced. With none,
// saving a card asks for nothing more than Manage.
func SetStepUp(s StepUp) {
	mu.Lock()
	defer mu.Unlock()
	stepUp = s
}

// SetMembers sets how the host counts a workspace's members, the floor of its seat limit
// (engine.WithMembers). With none, only the seats held are a floor.
func SetMembers(m engine.Members) {
	mu.Lock()
	defer mu.Unlock()
	members = m // read at each call: the built engine stays as it is
}

// countMembers is the engine's Members: the host's, if it set one.
func countMembers(ctx context.Context, ws, product string) (int, error) {
	mu.Lock()
	m := members
	mu.Unlock()
	if m == nil {
		return 0, nil
	}
	return m(ctx, ws, product)
}

// steppedUp runs the host's step-up check, if it set one.
func steppedUp(ctx context.Context, caller ntxctx.NTXContext, token string) error {
	mu.Lock()
	s := stepUp
	mu.Unlock()
	if s == nil {
		return nil
	}
	return s(ctx, caller, token)
}

// SetPublisher sets the publisher every event goes to inside its transaction (engine.WithPublisher).
// Without one, run Relay on a timer.
func SetPublisher(p engine.Publisher) {
	mu.Lock()
	defer mu.Unlock()
	publisher = p // read at each event: the engine and its collector stay as they are
}

// SetCollector sets the collector that charges what the engine says is due (budget/collect).
// Build it on Engine(db) after Register. With one set, charges are queued in the transaction
// that made them, a new card (POST /budget/internal/card) tries unpaid charges again, GET
// /budget/charges lists them, and POST /budget/internal/collect runs it.
func SetCollector(c *collect.Collector) {
	mu.Lock()
	defer mu.Unlock()
	collector = c
}

func currentCollector() *collect.Collector {
	mu.Lock()
	defer mu.Unlock()
	return collector
}

// publish is the engine's publisher: the collector first (charges), then the host's.
func publish(tx *gorm.DB, ev budget.Event) error {
	mu.Lock()
	c, p := collector, publisher
	mu.Unlock()
	if c != nil {
		if err := c.Enqueue(tx, ev); err != nil {
			return err
		}
	}
	if p != nil {
		return p(tx, ev)
	}
	return nil
}

// Products are the registered products, sorted.
func Products() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, 0, len(catalogs))
	for p := range catalogs {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Engine is the engine over db with the registered catalogues: hosts use it for the jobs that
// are theirs to schedule (Tick every few minutes, Relay when no publisher is set).
func Engine(db *gorm.DB) (*engine.Engine, error) {
	mu.Lock()
	defer mu.Unlock()
	if len(catalogs) == 0 {
		return nil, ErrNotConfigured
	}
	if built != nil && builtOn == db {
		return built, nil
	}
	cats := make([]*budget.Catalog, 0, len(catalogs))
	for _, c := range catalogs {
		cats = append(cats, c)
	}
	e, err := engine.New(db, cats...)
	if err != nil {
		return nil, err
	}
	e.WithClock(func() time.Time { return clock() })
	e.WithPublisher(publish)
	e.WithMembers(countMembers)
	built, builtOn = e, db
	return e, nil
}

// product is p, or the only registered product when p is empty.
func product(p string) (string, error) {
	mu.Lock()
	defer mu.Unlock()
	if p != "" {
		if _, ok := catalogs[p]; !ok {
			return "", fmt.Errorf("%w: %s", engine.ErrUnknownProduct, p)
		}
		return p, nil
	}
	if len(catalogs) == 1 {
		for k := range catalogs {
			return k, nil
		}
	}
	if len(catalogs) == 0 {
		return "", ErrNotConfigured
	}
	return "", fmt.Errorf("%w: name one of %v", engine.ErrUnknownProduct, keys())
}

func keys() []string {
	out := make([]string, 0, len(catalogs))
	for k := range catalogs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// authorize checks caller against the authorizer.
func authorize(ctx context.Context, caller ntxctx.NTXContext, prod string, act Action) error {
	if caller.WorkspaceID == "" {
		return ErrNoWorkspace
	}
	mu.Lock()
	a := authorizer
	mu.Unlock()
	if a == nil {
		if act == Read {
			return nil
		}
		return fmt.Errorf("%w: billing changes need the host's authorizer (budgets.SetAuthorizer)", ErrForbidden)
	}
	if err := a(ctx, caller, prod, act); err != nil {
		if errors.Is(err, ErrForbidden) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	return nil
}
