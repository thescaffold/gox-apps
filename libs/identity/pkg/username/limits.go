package username

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/thescaffold/gox-apps/libs/identity/pkg/abuse"
	"gorm.io/gorm"
)

// Limits on wrong tries. A PIN has a million values, so tries must be few; and whoever runs out of
// them must shut out nobody but themselves, as a class signs in at once, often from one address,
// and its usernames are easy to work out. So a wrong try counts against who makes it:
//
//   - A browser the same person signed in with before has tries of its own for them. Nobody else can
//     use those up: neither someone elsewhere, nor someone on another browser in the room.
//   - A browser that somebody of the workspace signed in with before (a shared phone) has tries of its
//     own too, for each username and in all.
//   - Any other browser shares its tries with its network address: for each username and in all.
//     Beyond that, tries from networks nobody of the workspace has signed in on share one number for
//     the whole workspace, which stops a guesser with many addresses. A school's own network is known
//     as soon as one person signed in there, or gave PINs out there (KnowNetwork), and is not in it.
//   - A username has so many tries a day from every browser that is not its person's, whatever the
//     network: that is the most anyone can guess at one person.
//
// What is left to a mischief-maker in the room is to use up the tries of a username before its
// person ever signed in on that browser. Giving that person a new PIN starts the count again (GivePIN).
//
// A name is counted whether or not there is such a username, so none of this says that there is.
var (
	ownMoment     = abuse.Limit{Max: 5, Window: 15 * time.Minute}
	ownDay        = abuse.Limit{Max: 30, Window: 24 * time.Hour}
	browserHour   = abuse.Limit{Max: 60, Window: time.Hour}
	addressName   = abuse.Limit{Max: 10, Window: time.Hour, PerAddress: true}
	addressHour   = abuse.Limit{Max: 200, Window: time.Hour, PerAddress: true}
	nameDay       = abuse.Limit{Max: 50, Window: 24 * time.Hour}
	workspaceDay  = abuse.Limit{Max: 500, Window: 24 * time.Hour}
	knownFor      = 90 * 24 * time.Hour
	placeOfDevice = "device:"
	placeOfPerson = "person:"
	placeOfNet    = "network:"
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

// Allow counts the try before it is made, so that many at once are not one. It answers how long to
// wait when there are none left. Good takes it back when the PIN was right.
func (l *Limits) Allow(ctx context.Context, t *Try) (bool, time.Duration, error) {
	ws, name := "pin:"+t.WorkspaceID+":", typed(t.Username)
	person, device, network, err := l.known(ctx, t, name)
	if err != nil {
		return false, 0, err
	}
	type rule struct {
		key string
		abuse.Limit
	}
	var rules []rule
	switch {
	case person:
		rules = []rule{{ws + "n:" + name + ":own:" + t.DeviceID, ownMoment}, {ws + "n:" + name + ":own24:" + t.DeviceID, ownDay}}
	case device:
		rules = []rule{{ws + "n:" + name + ":browser:" + t.DeviceID, ownMoment}, {ws + "browser:" + t.DeviceID, browserHour}, {ws + "n:" + name + ":day", nameDay}}
	default:
		rules = []rule{{ws + "n:" + name + ":at:" + t.Address, addressName}, {ws + "at:" + t.Address, addressHour}, {ws + "n:" + name + ":day", nameDay}}
		if !network {
			rules = append(rules, rule{ws + "strangers", workspaceDay})
		}
	}
	store := &abuse.Store{DB: l.DB, Now: l.Now}
	for _, r := range rules {
		ok, wait, err := store.Hit(ctx, r.key, r.Limit)
		if err != nil {
			return false, 0, err
		}
		t.keys = append(t.keys, r.key)
		if !ok {
			// It was not made: it counts against nothing else.
			return false, wait, l.back(ctx, t)
		}
	}
	return true, 0, nil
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

func (l *Limits) known(ctx context.Context, t *Try, name string) (person, device, network bool, err error) {
	var seen []string
	err = l.DB.WithContext(ctx).Raw(`SELECT "place" FROM "IdentityUsernamePlaces" WHERE "workspace_id" = ? AND "place" IN ? AND "seen_at" > ?`, t.WorkspaceID,
		[]string{placeOfPerson + pair(t.DeviceID, name), placeOfDevice + t.DeviceID, placeOfNet + t.Address}, l.now().Add(-knownFor)).Scan(&seen).Error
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
	return person, device, network, err
}

// SignedIn remembers the browser and network of somebody who signed in, not who it was.
func (l *Limits) SignedIn(ctx context.Context, t *Try, deviceID string) error {
	places := []string{}
	if deviceID != "" {
		places = append(places, placeOfDevice+deviceID, placeOfPerson+pair(deviceID, typed(t.Username)))
	}
	if t.Address != "" {
		places = append(places, placeOfNet+t.Address)
	}
	return l.know(ctx, t.WorkspaceID, places)
}

// KnowNetwork remembers a network as the workspace's: somebody who manages it gave PINs out there.
func (l *Limits) KnowNetwork(ctx context.Context, ws, address string) error {
	if address == "" {
		return nil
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
