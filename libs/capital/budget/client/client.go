// Package client is budget.Meter over capital's internal budget routes, for a product's
// services that do not hold capital's database. Calls are signed with HMAC_KEY
// (core/http.Client.Internal), so capital must share the key.
//
//	m := client.New("https://capital.internal/apps/capital", os.Getenv("HMAC_KEY"))
//	d, err := m.Check(ctx, ws, "origine", "app.s-1", budget.Units(1))
//	if err == nil && !d.Allow { … refuse, suggest d.Suggest … }
//	err = m.Start(ctx, ws, "origine", appID, "app.s-1", budget.Units(1))
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
	corehttp "github.com/thescaffold/gox-packages/libs/core/http"
)

// Error is a refused or failed call: Status is the HTTP status, Code capital's stable code
// (card_required, no_subscription, deleted…).
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("budget: %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("budget: %d: %s", e.Status, e.Message)
}

// Is matches the engine's errors by their code, so callers can use errors.Is with the
// sentinels below without importing the engine (and its database driver).
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code != "" && t.Code == e.Code
}

// Sentinels for errors.Is.
var (
	ErrCardRequired   = &Error{Code: "card_required"}
	ErrNoSubscription = &Error{Code: "no_subscription"}
	ErrDeleted        = &Error{Code: "deleted"}
	ErrNotConfigured  = &Error{Code: "not_configured"}
)

// Client calls capital's internal budget routes at Base (capital's mount, without /budget).
type Client struct {
	Base string
	HTTP *corehttp.Client
}

// New is a client for capital at base, signing with hmacKey.
func New(base, hmacKey string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: corehttp.New(hmacKey)}
}

var _ budget.Meter = (*Client)(nil)

type usage struct {
	Workspace string `json:"workspace"`
	Product   string `json:"product"`
	SKU       string `json:"sku,omitempty"`
	Entity    string `json:"entity,omitempty"`
	Qty       int64  `json:"qty,omitempty"`
	Key       string `json:"key,omitempty"`
}

// call posts body to /budget/internal/<op> and decodes the envelope's data into out (if set).
// It does not retry: a signed call's nonce is good once, and Record and Reserve carry their own
// keys for the caller's retries.
func (c *Client) call(ctx context.Context, op string, body usage, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ok, status, statusText, errBody, data := c.HTTP.Internal(http.MethodPost, c.Base+"/budget/internal/"+op, body, nil, nil, 0)
	env, _ := data.(map[string]any)
	if !ok {
		e := &Error{Status: status, Message: statusText}
		if env != nil {
			if m, _ := env["message"].(string); m != "" {
				e.Message = m
			}
			e.Code, _ = env["code"].(string)
		} else if s, _ := errBody.(string); s != "" {
			e.Message = s
		}
		return e
	}
	if out == nil {
		return nil
	}
	if env == nil {
		return errors.New("budget: reply is not an envelope")
	}
	raw, err := json.Marshal(env["data"])
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (c *Client) Record(ctx context.Context, ws, product, sku string, qty int64, key string) error {
	return c.call(ctx, "record", usage{Workspace: ws, Product: product, SKU: sku, Qty: qty, Key: key}, nil)
}

func (c *Client) Reserve(ctx context.Context, ws, product, sku string, qty int64, key string) error {
	return c.call(ctx, "reserve", usage{Workspace: ws, Product: product, SKU: sku, Qty: qty, Key: key}, nil)
}

func (c *Client) Release(ctx context.Context, ws, product, sku string, qty int64) error {
	return c.call(ctx, "release", usage{Workspace: ws, Product: product, SKU: sku, Qty: qty}, nil)
}

func (c *Client) Start(ctx context.Context, ws, product, entity, sku string, qty int64) error {
	return c.call(ctx, "start", usage{Workspace: ws, Product: product, Entity: entity, SKU: sku, Qty: qty}, nil)
}

func (c *Client) Stop(ctx context.Context, ws, product, entity string) error {
	return c.call(ctx, "stop", usage{Workspace: ws, Product: product, Entity: entity}, nil)
}

func (c *Client) Check(ctx context.Context, ws, product, sku string, qty int64) (budget.Decision, error) {
	var d budget.Decision
	err := c.call(ctx, "check", usage{Workspace: ws, Product: product, SKU: sku, Qty: qty}, &d)
	return d, err
}

// Card tells capital the workspace added a card.
func (c *Client) Card(ctx context.Context, ws, product string) error {
	return c.call(ctx, "card", usage{Workspace: ws, Product: product}, nil)
}

// RenewalFailed tells capital the month's charge was declined.
func (c *Client) RenewalFailed(ctx context.Context, ws, product string) error {
	return c.call(ctx, "renewal-failed", usage{Workspace: ws, Product: product}, nil)
}

// Paid tells capital an outstanding charge was paid.
func (c *Client) Paid(ctx context.Context, ws, product string) error {
	return c.call(ctx, "paid", usage{Workspace: ws, Product: product}, nil)
}
