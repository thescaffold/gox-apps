package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	_ = os.WriteFile(good, []byte(`{"product": "p", "currency": "USD", "items": [
	  {"sku": "s-1", "kind": "hourly", "unit": "instance hour", "price": "7", "prices": {"NGN": "9800"}, "cost": "3.90", "feeBP": 1000, "marginBP": 3500, "halt": "pause"}],
	  "bands": [{"key": "b-10", "amount": "10", "prices": {"NGN": "14000"}}, {"key": "free", "amount": "0", "hidden": true, "included": {"s-1": "730"}}]}`), 0o600)
	var out bytes.Buffer
	if err := check(&out, good, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"7.00", "9800.00", "3.90", "4.33", "38.1%", "free (hidden)", "730.00 s-1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte(`{"product": "p", "currency": "USD", "items": [{"sku": "x", "kind": "counted", "unit": "u", "price": "1", "cost": "5", "feeBP": 1000, "marginBP": 3500, "halt": "keep"}], "bands": []}`), 0o600)
	if err := check(&out, bad, time.Now()); err == nil || !strings.Contains(err.Error(), "below break-even") {
		t.Fatalf("bad file: %v", err)
	}
	if money(-1_500_000) != "-1.50" || money(390) != "0.00039" || cents(4_995_000) != 5_000_000 {
		t.Fatal("money formatting")
	}
}
