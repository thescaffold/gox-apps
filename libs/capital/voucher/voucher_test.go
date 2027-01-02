package voucher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/awesome-goose/goose/modules/sql"
	"github.com/thescaffold/gox-apps/libs/capital/migrations"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("CAPITAL_TEST_DB_URL")
	if dsn == "" {
		t.Skip("CAPITAL_TEST_DB_URL not set; skipping integration test")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := db.DB()
	t.Cleanup(func() { _ = raw.Close() })
	q := (&sql.Query{}).With(&sql.Db{DB: db})
	for i := 0; i < 2; i++ { // a second run changes nothing
		for _, m := range []sql.Migration{&migrations.CreateCapitalVoucherTypes{}, &migrations.CreateCapitalVouchers{}, &migrations.AddCapitalVoucherCodes{}} {
			if err := m.Run(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Exec(`DELETE FROM "CapitalVouchers"; DELETE FROM "CapitalVoucherTypes"`).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func TestOffOf(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	before, after := now.Add(-time.Hour), now.Add(time.Hour)
	for _, c := range []struct {
		name string
		code Code
		cur  string
		off  int64
		err  error
	}{
		{"percent", Code{Kind: Percent, Amount: 1500}, "NGN", 2_250_000, nil},
		{"percent rounds half a unit up", Code{Kind: Percent, Amount: 1}, "NGN", 1500, nil},
		{"all of it", Code{Kind: Percent, Amount: Whole}, "USD", 15_000_000, nil},
		{"fixed", Code{Kind: Fixed, Amount: 500_000, Currency: "NGN"}, "ngn", 500_000, nil},
		{"fixed above the price", Code{Kind: Fixed, Amount: 99_000_000, Currency: "NGN"}, "NGN", 15_000_000, nil},
		{"another currency", Code{Kind: Fixed, Amount: 500_000, Currency: "NGN"}, "USD", 0, ErrCurrency},
		{"off", Code{Kind: Percent, Amount: 100, Off: true}, "NGN", 0, ErrOff},
		{"early", Code{Kind: Percent, Amount: 100, StartsAt: &after}, "NGN", 0, ErrEarly},
		{"late", Code{Kind: Percent, Amount: 100, EndsAt: &before}, "NGN", 0, ErrExpired},
		{"another item", Code{Kind: Percent, Amount: 100, Items: []string{"b"}}, "NGN", 0, ErrItem},
		{"its item", Code{Kind: Percent, Amount: 100, Items: []string{"b", "a"}}, "NGN", 150_000, nil},
	} {
		off, err := c.code.OffOf(15_000_000, c.cur, "a", now)
		if off != c.off || !errors.Is(err, c.err) {
			t.Errorf("%s: %d %v, want %d %v", c.name, off, err, c.off, c.err)
		}
	}
	// 15% of 333 is 49.95
	if got := PartOf(333, 1500); got != 50 {
		t.Errorf("15%% of 333 = %d", got)
	}
	if got := PartOf(1<<60, Whole); got != 1<<60 {
		t.Errorf("all of a great amount = %d", got)
	}
}

func TestCodes(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	if _, err := Save(ctx, db, Code{WorkspaceID: "ws1", Token: "no spaces here", Kind: Percent, Amount: 10}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a code with spaces: %v", err)
	}
	c, err := Save(ctx, db, Code{WorkspaceID: "ws1", Token: "early15", Kind: Percent, Amount: 1500, Items: []string{"course-1"}, Uses: 2, UsesEach: 1})
	if err != nil || c.Token != "EARLY15" || c.Uses != 2 || len(c.Items) != 1 {
		t.Fatalf("saved = %+v %v", c, err)
	}
	if _, err := Save(ctx, db, Code{WorkspaceID: "ws1", Token: "Early15", Kind: Percent, Amount: 100}); !errors.Is(err, ErrTaken) {
		t.Errorf("the same code twice: %v", err)
	}
	if _, err := Save(ctx, db, Code{WorkspaceID: "ws2", Token: "EARLY15", Kind: Percent, Amount: 100}); err != nil {
		t.Errorf("another workspace's own: %v", err)
	}
	if _, err := Get(ctx, db, "ws2", c.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another workspace reads it: %v", err)
	}
	until := time.Now().Add(time.Hour)
	in := HoldInput{Workspace: "ws1", Token: "early15", User: "u1", Reference: "o1", Item: "course-1", Currency: "NGN", Amount: 10_000, Until: until}
	hold := func(in HoldInput) (off int64, err error) {
		err = db.Transaction(func(tx *gorm.DB) error { _, off, err = Hold(ctx, tx, in); return err })
		return off, err
	}
	for i := 0; i < 2; i++ {
		if off, err := hold(in); err != nil || off != 1500 {
			t.Fatalf("hold %d: %d %v", i, off, err)
		}
	}
	second := in
	second.Reference = "o2"
	if _, err := hold(second); !errors.Is(err, ErrUsedEach) {
		t.Errorf("a second use by one buyer: %v", err)
	}
	second.User = "u2"
	if _, err := hold(second); err != nil {
		t.Errorf("another buyer: %v", err)
	}
	third := second
	third.User, third.Reference = "u3", "o3"
	if _, err := hold(third); !errors.Is(err, ErrUsedUp) {
		t.Errorf("a third use of two: %v", err)
	}
	if err := Release(ctx, db, "ws1", "o2"); err != nil {
		t.Fatal(err)
	}
	if _, err := hold(third); err != nil {
		t.Errorf("after one was given back: %v", err)
	}
	// o2 was paid after all: it counts, above the limit
	for _, ref := range []string{"o1", "o2"} {
		if err := Spend(ctx, db, "ws1", ref); err != nil {
			t.Fatal(err)
		}
	}
	if err := Release(ctx, db, "ws1", "o1"); err != nil {
		t.Fatal(err)
	}
	list, err := List(ctx, db, "ws1")
	if err != nil || len(list) != 1 || list[0].Used != 2 || list[0].Held != 1 {
		t.Errorf("list = %+v %v", list, err)
	}
	// o4 gave its use up, somebody else has the last one, and then o4 is paid: that is not within the limit
	if _, err := Save(ctx, db, Code{WorkspaceID: "ws1", Token: "once", Kind: Percent, Amount: 9000, Uses: 1, UsesEach: 1}); err != nil {
		t.Fatal(err)
	}
	one := HoldInput{Workspace: "ws1", Token: "once", User: "u4", Reference: "o4", Currency: "NGN", Amount: 10_000, Until: until}
	if _, err := hold(one); err != nil {
		t.Fatal(err)
	}
	if err := Release(ctx, db, "ws1", "o4"); err != nil {
		t.Fatal(err)
	}
	one.User, one.Reference = "u5", "o5"
	if _, err := hold(one); err != nil {
		t.Fatal(err)
	}
	if err := Take(ctx, db, "ws1", "o4"); !errors.Is(err, ErrUsedUp) {
		t.Errorf("taken when it was used up: %v", err)
	}
	for range 2 { // what is held is the order's
		if err := Take(ctx, db, "ws1", "o5"); err != nil {
			t.Errorf("taking what was held: %v", err)
		}
	}
	if err := Take(ctx, db, "ws1", "an order without a code"); err != nil {
		t.Error(err)
	}
	if got, _ := Find(ctx, db, "ws1", "once"); got.Used != 1 || got.Held != 0 {
		t.Errorf("once = %+v", got)
	}
	// with more uses it is within the limit for o4 again, and not for another order of u5's
	got, _ := Find(ctx, db, "ws1", "once")
	got.Uses = 9
	if _, err := Save(ctx, db, *got); err != nil {
		t.Fatal(err)
	}
	if err := Take(ctx, db, "ws1", "o4"); err != nil {
		t.Errorf("taken again: %v", err)
	}
	if err := db.Exec(`INSERT INTO "CapitalVouchers" ("id", "created_at", "updated_at", "user_id", "client_id", "workspace_id", "voucher_type_id", "status", "reference", "value", "expires_at")
		VALUES ('v6', now(), now(), 'u5', 'shop', 'ws1', ?, 'released', 'o6', 1, now())`, got.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := Take(ctx, db, "ws1", "o6"); !errors.Is(err, ErrUsedEach) {
		t.Errorf("a second use of one buyer's: %v", err)
	}

	if err := Forget(ctx, db, "ws1", "u1"); err != nil {
		t.Fatal(err)
	}
	var n int64
	db.Raw(`SELECT count(*) FROM "CapitalVouchers" WHERE "user_id" = 'u1'`).Scan(&n)
	if n != 0 {
		t.Error("the buyer is still named")
	}
	// a hold that ran out is a use to have again
	if err := db.Exec(`UPDATE "CapitalVouchers" SET "expires_at" = now() - interval '1 minute' WHERE "reference" = 'o3'`).Error; err != nil {
		t.Fatal(err)
	}
	if got, _ := Get(ctx, db, "ws1", c.ID); got.Held != 0 {
		t.Errorf("held = %d after it ran out", got.Held)
	}
}

// TestManyBuyers: 40 buyers at the same moment, 7 uses.
func TestManyBuyers(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	if _, err := Save(ctx, db, Code{WorkspaceID: "ws1", Token: "RUSH", Kind: Fixed, Amount: 100, Currency: "NGN", Uses: 7}); err != nil {
		t.Fatal(err)
	}
	raw, _ := db.DB()
	raw.SetMaxOpenConns(12)
	var wg sync.WaitGroup
	var mu sync.Mutex
	got, full := 0, 0
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := db.Transaction(func(tx *gorm.DB) error {
				_, _, err := Hold(ctx, tx, HoldInput{Workspace: "ws1", Token: "RUSH", User: fmt.Sprint("u", i), Reference: fmt.Sprint("o", i), Currency: "NGN", Amount: 500, Until: time.Now().Add(time.Hour)})
				return err
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				got++
			case errors.Is(err, ErrUsedUp):
				full++
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got != 7 || full != 33 {
		t.Errorf("%d got the code and %d did not, want 7 and 33", got, full)
	}
}
