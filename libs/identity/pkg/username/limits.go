package username

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"strings"
	"time"

	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"gorm.io/gorm"
)

// Limits on wrong tries. A PIN has a million values, so tries must be few; and whoever runs out of
// them must not shut out others, as a class signs in at once, often from one address, and its
// usernames are easy to work out. So a wrong try counts against who makes it:
//
//   - A browser the same person signed in with before has tries of its own for them (ownMoment,
//     ownDay). Nobody else can use those up.
//   - Any other try counts for the username: at its address, or on its browser when somebody of the
//     workspace signed in with it before (a shared phone); and in a day for the whole place it comes
//     from. A network of the workspace is a place of its own, and everywhere else is one together, so
//     nobody outside a school can use up tries in it. Out of these, a try is refused.
//   - It also counts with all other usernames: for its browser or address, and in a day for its place.
//     These shared counts stop a guesser who goes through many names. They never refuse a try by
//     themselves, as anyone could use them up with names that do not exist: once one is used up, each
//     username still has a few tries a day (spareDay, spareAddress), and only without those is a try
//     refused.
//
// A network is the workspace's once PINs were given out there (KnowNetwork) or a class of people
// (networkPeople) signed in there. One account makes a few browsers known a day (browsersDay), so
// signing in over and over does not make more tries.
//
// What is left to a mischief-maker is to go through a class name by name: from the same address, or
// from several addresses against people at networks that are not the workspace's. It shuts out people
// on browsers they never used, for an hour or a day. Giving a person a new PIN starts their count
// again (GivePIN), and giving PINs out at an address starts that address again.
//
// A name is counted whether or not there is such a username, so none of this says that there is.
var (
	ownMoment     = abuse.Limit{Max: 5, Window: 15 * time.Minute}
	ownDay        = abuse.Limit{Max: 30, Window: 24 * time.Hour}
	browserName   = abuse.Limit{Max: 5, Window: 15 * time.Minute}
	addressName   = abuse.Limit{Max: 10, Window: time.Hour, PerAddress: true}
	addressDay    = abuse.Limit{Max: 20, Window: 24 * time.Hour, PerAddress: true}
	nameDay       = abuse.Limit{Max: 50, Window: 24 * time.Hour}
	browserHour   = abuse.Limit{Max: 60, Window: time.Hour}
	addressHour   = abuse.Limit{Max: 200, Window: time.Hour, PerAddress: true}
	browsersHour  = abuse.Limit{Max: 400, Window: time.Hour, PerAddress: true}
	strangersDay  = abuse.Limit{Max: 500, Window: 24 * time.Hour}
	knownDay      = abuse.Limit{Max: 1000, Window: 24 * time.Hour}
	networkDay    = abuse.Limit{Max: 2000, Window: 24 * time.Hour}
	spareDay      = abuse.Limit{Max: 10, Window: 24 * time.Hour}
	spareAddress  = abuse.Limit{Max: 3, Window: 24 * time.Hour, PerAddress: true}
	browsersDay   = abuse.Limit{Max: 5, Window: 24 * time.Hour}
	networkPeople = 10
	knownFor      = 90 * 24 * time.Hour
	placeOfDevice = "device:"
	placeOfPerson = "person:"
	placeOfNet    = "network:"
	placeOfSignIn = "at:"
)

// Limits keeps the counts, in the database as pkg/abuse does.
type Limits struct {
	DB  *gorm.DB
	Now func() time.Time
}

func (l *Limits) now() time.Time {
	if l.Now != nil {
		return l.Now().UTC()
	}
	return time.Now().UTC()
}

// Try is one try at a PIN: where it comes from and whose it says it is.
type Try struct {
	WorkspaceID, Username string
	// DeviceID is the browser's (its cookie, which only it knows), "" for none.
	DeviceID, Address string
	keys              []string
}

// typed is the name as it is counted: as it is looked up (Normal), so that another way to write a
// name (full-width letters, say) has no tries of its own; anything else cut to the length of one.
func typed(v string) string {
	if un, err := Normal(v); err == nil {
		return un
	}
	v = strings.ToLower(strings.TrimSpace(v))
	if len(v) > maxLength {
		v = v[:maxLength]
	}
	return strings.ToValidUTF8(v, "")
}

type rule struct {
	key string
	abuse.Limit
}

// networkOf is the network an address is counted as: itself, or the /64 of an IPv6 address, as one
// household or school has all of those and every phone in it another.
func networkOf(address string) string {
	address = strings.TrimSpace(address)
	a, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	if a = a.Unmap().WithZone(""); a.Is4() {
		return a.String()
	}
	p, _ := a.Prefix(64)
	return p.String()
}

// Allow counts the try before it is made, so that many at once are not one. It answers how long to
// wait when there are none left. Good takes it back when the PIN was right.
func (l *Limits) Allow(ctx context.Context, t *Try) (bool, time.Duration, error) {
	ws, name := "pin:"+t.WorkspaceID+":", typed(t.Username)
	t.Address = networkOf(t.Address)
	person, device, network, err := l.known(ctx, t, name)
	if err != nil {
		return false, 0, err
	}
	n, at := ws+"n:"+name+":", ws+"at:"+t.Address
	if person {
		wait, err := l.hit(ctx, t, rule{n + "own:" + t.DeviceID, ownMoment}, rule{n + "own24:" + t.DeviceID, ownDay})
		return l.answer(ctx, t, wait, err)
	}

	place := "elsewhere"
	if network {
		place = "net:" + t.Address
	}
	mine := []rule{{n + "at:" + t.Address, addressName}}
	shared := []rule{{at, addressHour}}
	if device {
		mine = []rule{{n + "browser:" + t.DeviceID, browserName}}
		shared = []rule{{ws + "browser:" + t.DeviceID, browserHour}, {at + ":browsers", browsersHour}}
	}
	spare := []rule{{n + "spare:" + place, spareDay}}
	switch {
	case network:
		shared = append(shared, rule{ws + place, networkDay})
	case device:
		shared = append(shared, rule{ws + "browsers", knownDay})
	default:
		shared = append(shared, rule{ws + "strangers", strangersDay})
	}
	if !network {
		mine = append(mine, rule{n + "at24:" + t.Address, addressDay})
		spare = append(spare, rule{n + "spareat:" + t.Address, spareAddress})
	}
	mine = append(mine, rule{n + "day:" + place, nameDay})

	if wait, err := l.hit(ctx, t, mine...); err != nil || wait > 0 {
		return l.answer(ctx, t, wait, err)
	}
	wait := time.Duration(0)
	for _, r := range shared {
		w, err := l.hit(ctx, t, r)
		if err != nil {
			return false, 0, err
		}
		wait = max(wait, w)
	}
	if wait > 0 {
		more, err := l.hit(ctx, t, spare...)
		return l.answer(ctx, t, min(wait, more), err)
	}
	return true, 0, nil
}

// hit counts t under rules. It stops at one that is used up and answers how long that one lasts.
func (l *Limits) hit(ctx context.Context, t *Try, rules ...rule) (time.Duration, error) {
	store := &abuse.Store{DB: l.DB, Now: l.Now}
	for _, r := range rules {
		ok, wait, err := store.Hit(ctx, r.key, r.Limit)
		if err != nil {
			return 0, err
		}
		t.keys = append(t.keys, r.key)
		if !ok {
			return max(wait, time.Second), nil
		}
	}
	return 0, nil
}

// answer refuses t when there is a wait: it was not made, so it counts against nothing.
func (l *Limits) answer(ctx context.Context, t *Try, wait time.Duration, err error) (bool, time.Duration, error) {
	if err != nil || wait == 0 {
		return err == nil, 0, err
	}
	return false, wait, l.back(ctx, t)
}

func (l *Limits) back(ctx context.Context, t *Try) error {
	if len(t.keys) == 0 {
		return nil
	}
	err := l.DB.WithContext(ctx).Exec(`UPDATE "IdentityRateCounters" SET "count" = GREATEST("count" - 1, 0) WHERE "key" IN ?`, t.keys).Error
	t.keys = nil
	return err
}

// Good is for a right PIN: it does not count, and the browser's own tries for the person start again.
func (l *Limits) Good(ctx context.Context, t *Try) error {
	if err := l.back(ctx, t); err != nil {
		return err
	}
	if t.DeviceID == "" {
		return nil
	}
	n := "pin:" + t.WorkspaceID + ":n:" + typed(t.Username)
	return l.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityRateCounters" WHERE "key" IN ?`, []string{n + ":own:" + t.DeviceID, n + ":browser:" + t.DeviceID}).Error
}

// Forget starts the counts of one username again.
func (l *Limits) Forget(ctx context.Context, ws, name string) error {
	return l.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityRateCounters" WHERE starts_with("key", ?)`, "pin:"+ws+":n:"+typed(name)+":").Error
}

// pair stands for a person on a browser, and names neither.
func pair(deviceID, name string) string {
	sum := sha256.Sum256([]byte(deviceID + "|" + name))
	return hex.EncodeToString(sum[:])
}

// signIn stands for a person who signed in at an address. It is cut short, so that it counts people
// and hardly says who they are.
func signIn(address, name string) string {
	sum := sha256.Sum256([]byte(address + "|" + name))
	return placeOfSignIn + address + ":" + hex.EncodeToString(sum[:2])
}

func (l *Limits) known(ctx context.Context, t *Try, name string) (person, device, network bool, err error) {
	since := l.now().Add(-knownFor)
	var seen []string
	err = l.DB.WithContext(ctx).Raw(`SELECT "place" FROM "IdentityUsernamePlaces" WHERE "workspace_id" = ? AND "place" IN ? AND "seen_at" > ?`, t.WorkspaceID,
		[]string{placeOfPerson + pair(t.DeviceID, name), placeOfDevice + t.DeviceID, placeOfNet + t.Address}, since).Scan(&seen).Error
	for _, p := range seen {
		switch {
		case strings.HasPrefix(p, placeOfNet):
			network = t.Address != ""
		case t.DeviceID == "":
		case strings.HasPrefix(p, placeOfPerson):
			person = true
		default:
			device = true
		}
	}
	if err == nil && !person && !network && t.Address != "" {
		var people int
		err = l.DB.WithContext(ctx).Raw(`SELECT count(*) FROM "IdentityUsernamePlaces" WHERE "workspace_id" = ? AND starts_with("place", ?) AND "seen_at" > ?`,
			t.WorkspaceID, placeOfSignIn+t.Address+":", since).Scan(&people).Error
		network = people >= networkPeople
	}
	return person, device, network, err
}

// SignedIn remembers the browser and network of somebody who signed in, not who it was.
func (l *Limits) SignedIn(ctx context.Context, t *Try, deviceID string) error {
	name, address := typed(t.Username), networkOf(t.Address)
	places := []string{}
	if deviceID != "" {
		places = append(places, placeOfPerson+pair(deviceID, name))
		var known bool
		err := l.DB.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM "IdentityUsernamePlaces" WHERE "workspace_id" = ? AND "place" = ? AND "seen_at" > ?)`,
			t.WorkspaceID, placeOfDevice+deviceID, l.now().Add(-knownFor)).Scan(&known).Error
		if err == nil && !known {
			known, _, err = (&abuse.Store{DB: l.DB, Now: l.Now}).Hit(ctx, "pin:"+t.WorkspaceID+":made:"+name, browsersDay)
		}
		if err != nil {
			return err
		}
		if known {
			places = append(places, placeOfDevice+deviceID)
		}
	}
	if address != "" {
		places = append(places, signIn(address, name))
	}
	return l.know(ctx, t.WorkspaceID, places)
}

// KnowNetwork remembers a network as the workspace's: somebody who manages it gave PINs out there.
// What was counted there for everybody together starts again.
func (l *Limits) KnowNetwork(ctx context.Context, ws, address string) error {
	if address = networkOf(address); address == "" {
		return nil
	}
	at := "pin:" + ws + ":at:" + address
	if err := l.DB.WithContext(ctx).Exec(`DELETE FROM "IdentityRateCounters" WHERE "key" IN ?`, []string{at, at + ":browsers", "pin:" + ws + ":net:" + address}).Error; err != nil {
		return err
	}
	return l.know(ctx, ws, []string{placeOfNet + address})
}

func (l *Limits) know(ctx context.Context, ws string, places []string) error {
	db, now := l.DB.WithContext(ctx), l.now()
	for _, p := range places {
		if err := db.Exec(`INSERT INTO "IdentityUsernamePlaces" ("workspace_id", "place", "seen_at") VALUES (?, ?, ?)
			ON CONFLICT ("workspace_id", "place") DO UPDATE SET "seen_at" = EXCLUDED."seen_at"`, ws, p, now).Error; err != nil {
			return err
		}
	}
	return db.Exec(`DELETE FROM "IdentityUsernamePlaces" WHERE "seen_at" < ?`, now.Add(-knownFor)).Error
}
