package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
)

// fake answers like capital's budget routes: an NTX envelope.
func fake(t *testing.T, seen *[]map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("authorization"), "hmac ") || r.Header.Get("x-ntx-nonce") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"error","message":"unsigned","code":"unauthorized"}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["path"] = r.URL.Path
		*seen = append(*seen, body)
		w.Header().Set("content-type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/check"):
			_, _ = w.Write([]byte(`{"status":"success","data":{"allow":false,"reason":"halted","monthly":25000000,"suggest":"o-50"}}`))
		case body["workspace"] == "ws-nocard":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"status":"error","message":"budget: a card is required","code":"card_required"}`))
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":null}`))
		}
	}))
}

func TestClient(t *testing.T) {
	var seen []map[string]any
	srv := fake(t, &seen)
	defer srv.Close()
	c := New(srv.URL+"/apps/capital/", "secret")
	ctx := context.Background()

	if err := c.Record(ctx, "ws1", "origine", "minute", budget.Units(3), "k1"); err != nil {
		t.Fatal(err)
	}
	last := seen[len(seen)-1]
	if last["path"] != "/apps/capital/budget/internal/record" || last["workspace"] != "ws1" || last["sku"] != "minute" ||
		last["qty"].(float64) != 3e6 || last["key"] != "k1" {
		t.Fatalf("record sent %v", last)
	}
	if err := c.Start(ctx, "ws1", "origine", "db-1", "db-xs", budget.Units(1)); err != nil {
		t.Fatal(err)
	}
	if last = seen[len(seen)-1]; last["entity"] != "db-1" || last["path"] != "/apps/capital/budget/internal/start" {
		t.Fatalf("start sent %v", last)
	}
	for name, call := range map[string]func() error{
		"reserve": func() error { return c.Reserve(ctx, "ws1", "origine", "seat", budget.Units(1), "s1") },
		"release": func() error { return c.Release(ctx, "ws1", "origine", "seat", budget.Units(1)) },
		"stop":    func() error { return c.Stop(ctx, "ws1", "origine", "db-1") },
		"paid":    func() error { return c.Paid(ctx, "ws1", "origine") },
		"renewal": func() error { return c.RenewalFailed(ctx, "ws1", "origine") },
	} {
		if err := call(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	d, err := c.Check(ctx, "ws1", "origine", "db-xs", budget.Units(1))
	if err != nil || d.Allow || d.Reason != "halted" || d.Suggest != "o-50" || d.Monthly != 25_000_000 {
		t.Fatalf("check = %+v, %v", d, err)
	}

	err = c.Card(ctx, "ws-nocard", "origine")
	var e *Error
	if !errors.Is(err, ErrCardRequired) || !errors.As(err, &e) || e.Status != http.StatusPaymentRequired {
		t.Fatalf("card required: %v", err)
	}
	if errors.Is(err, ErrDeleted) {
		t.Fatal("card_required matched deleted")
	}

	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.Record(ctx2, "ws1", "origine", "minute", 1, "k2"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context: %v", err)
	}

	down := New("http://127.0.0.1:1", "secret")
	if err := down.Stop(ctx, "ws1", "origine", "db-1"); err == nil {
		t.Fatal("no error from a server that is down")
	}
}
