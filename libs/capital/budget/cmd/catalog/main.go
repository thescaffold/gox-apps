// Command catalog checks catalogue files (budget.ParseCatalog) and prints each one for review:
// every item's price, cost, break-even and the margin it really earns, and every band.
//
//	go run github.com/thescaffold/gox-apps/libs/capital/budget/cmd/catalog catalog.json …
//
// It exits 1 if a file does not parse or validate, so a product's CI can run it.
package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/thescaffold/gox-apps/libs/capital/budget"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: catalog FILE.json …")
		os.Exit(2)
	}
	failed := false
	for _, path := range os.Args[1:] {
		if err := check(os.Stdout, path, time.Now().UTC()); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", path, err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func check(w io.Writer, path string, now time.Time) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	c, err := budget.ParseCatalog(data)
	if err != nil {
		return err
	}
	return Print(w, c, now)
}

// money writes micro-units as a decimal with no trailing zeros past the cents.
func money(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := fmt.Sprintf("%d.%06d", v/budget.Micro, v%budget.Micro)
	s = strings.TrimRight(s, "0")
	if i := strings.IndexByte(s, '.'); len(s)-i < 3 {
		s += strings.Repeat("0", 3-(len(s)-i))
	}
	if neg {
		s = "-" + s
	}
	return s
}

// cents rounds micro-units to the nearest cent.
func cents(v int64) int64 {
	const c = budget.Micro / 100
	if v < 0 {
		return -cents(-v)
	}
	return (v + c/2) / c * c
}

// Print writes c for review. Hourly items are shown per month (730 hours), as they are sold.
func Print(w io.Writer, c *budget.Catalog, now time.Time) error {
	cur := c.Currencies()
	fmt.Fprintf(w, "%s (%s", c.Product, c.Currency)
	for _, k := range cur {
		fmt.Fprintf(w, ", %s", k)
	}
	fmt.Fprintf(w, ")  trial cap %s\n\n", money(c.TrialCap))

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	head := "sku\tkind\tunit\tbudget\tprice\tcost\tbreak-even\tmargin\ttarget\thalt\t"
	for _, k := range cur {
		head += k + "\t"
	}
	fmt.Fprintln(tw, head)
	for _, it := range c.Items {
		per := int64(1)
		unit := it.Unit
		if it.Kind == budget.Hourly {
			per, unit = budget.HoursPerMonth, "month"
		}
		status := ""
		if !it.To.IsZero() && !now.Before(it.To) {
			status = " (ended)"
		} else if !it.From.IsZero() && now.Before(it.From) {
			status = " (from " + it.From.Format("2006-01-02") + ")"
		}
		show := func(v int64) string {
			if per == 1 {
				return money(v)
			}
			return money(cents(v * per)) // a monthly price spread over 730 hours, back to the cent
		}
		cost, be, actual, target := "", "", "", ""
		if it.Cost > 0 {
			cost, be = show(it.Cost), show(it.BreakEven())
			if it.Price > 0 {
				actual = fmt.Sprintf("%.1f%%", float64(it.Price-it.BreakEven())*100/float64(it.Price))
			}
			target = fmt.Sprintf("%.0f%%", float64(it.MarginBP)/100)
		}
		b := it.Budget
		if b == "" {
			b = "band"
		}
		row := fmt.Sprintf("%s%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t", it.SKU, status, it.Kind, unit, b, show(it.Price), cost, be, actual, target, it.Halt)
		for _, k := range cur {
			p, _ := it.PriceIn(k, c.Currency)
			row += show(p) + "\t"
		}
		fmt.Fprintln(tw, row)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	head = "band\tbudget\tamount\t"
	for _, k := range cur {
		head += k + "\t"
	}
	fmt.Fprintln(tw, head+"included\t")
	for _, b := range c.Bands {
		name := b.Key
		switch {
		case b.Hidden:
			name += " (hidden)"
		case b.Custom:
			name += " (custom)"
		}
		bud := b.Budget
		if bud == "" {
			bud = "band"
		}
		row := fmt.Sprintf("%s\t%s\t%s\t", name, bud, money(b.Amount))
		for _, k := range cur {
			p, _ := b.AmountIn(k, c.Currency)
			row += money(p) + "\t"
		}
		var inc []string
		for sku, q := range b.Included {
			inc = append(inc, fmt.Sprintf("%s %s", money(q), sku))
		}
		sort.Strings(inc)
		fmt.Fprintln(tw, row+strings.Join(inc, ", ")+"\t")
	}
	return tw.Flush()
}
