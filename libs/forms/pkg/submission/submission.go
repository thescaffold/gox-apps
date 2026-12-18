// Package submission tells a host about each form submission, so it can act on
// it (feed it to intake, record consent, send a notice) without polling the
// form logs.
package submission

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// Submission is one stored submission of a form (POST /one/:id).
type Submission struct {
	FormID      string
	WorkspaceID string // the form's workspace
	// Values holds each submitted field as it was stored, by field key.
	Values map[string]string
	// LogIDs are the FormLog rows written, one per field.
	LogIDs []string
	// IP is the submitter's address and UserID the signed-in submitter, if any
	// (a form is public, so usually none).
	IP     string
	UserID string
	At     time.Time
}

// Hook acts on a stored submission. Its error is returned to the submitter as a
// failure (500), though the submission is already stored: a hook that must not
// lose work should hand it to a queue and return.
type Hook func(ctx context.Context, s Submission) error

var (
	mu    sync.RWMutex
	hooks = map[int]Hook{}
	next  int
)

// OnSubmit registers h for every later submission, and returns a function that
// removes it. Hooks run in the order they were registered.
func OnSubmit(h Hook) (remove func()) {
	mu.Lock()
	defer mu.Unlock()
	id := next
	next++
	hooks[id] = h
	return func() {
		mu.Lock()
		defer mu.Unlock()
		delete(hooks, id)
	}
}

// Notify runs every registered hook on s, all of them even when one fails, and
// joins their errors.
func Notify(ctx context.Context, s Submission) error {
	mu.RLock()
	ids := make([]int, 0, len(hooks))
	for id := range hooks {
		ids = append(ids, id)
	}
	fns := make([]Hook, 0, len(ids))
	sort.Ints(ids)
	for _, id := range ids {
		fns = append(fns, hooks[id])
	}
	mu.RUnlock()
	var errs []error
	for _, h := range fns {
		if err := h(ctx, s); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
