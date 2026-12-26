// Package username is a sign-in for people who have no email address or phone: a username and a PIN
// their workspace gives them. Children at a school, say. It is off until the host calls Use.
//
// Such an account belongs to its workspace, which makes it, gives the PIN out, gives another when it
// is forgotten, and can turn it into an ordinary account by adding an address (Contact). It is made
// for shared phones and for people who are easy to guess at, so:
//
//   - A username is one within its workspace, and works at that workspace's own address only
//     (entry.Site). The session it makes opens that workspace and no other, and cannot change the
//     account (pkg/entry, "bound").
//   - A sign-in that fails says the same whether or not there is such a username, and takes as long.
//   - A PIN given out is six random digits, never an obvious one. It is shown once, kept only as a
//     hash (PINKeyEnv), good for GivenFor, and replaced by the person's own the first time.
//   - Wrong tries count against who makes them (limits.go), so that going through made-up names, or
//     guessing from outside, does not shut a class out.
//   - It is for people who manage nothing. Rules.May says who that is: it is asked when an account is
//     made and at every sign-in, and the host refuses giving such a person more (HeldBy).
package username

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/mfa"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/revocation"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
)

const (
	// Type is IdentityUsers.type of an account that signs in with a username.
	Type = "username"
	// GivenFor is how long a PIN given out waits to be used.
	GivenFor = 30 * 24 * time.Hour
	// SessionFor is how long a sign-in lasts, unless the person says the browser is their own.
	SessionFor = 12 * time.Hour

	minLength = 3
	maxLength = 40
)

var (
	ErrNotFound = errors.New("there is no such account")
	ErrTaken    = errors.New("that username is taken")
	ErrInvalid  = errors.New("a username is 3 to 40 letters, digits, dots, hyphens or underscores, and starts and ends with a letter or digit")
	// ErrWrong is every way a sign-in can fail; it never says which.
	ErrWrong = errors.New("the username or PIN is not right")
)

// Rules is what a host provides.
type Rules struct {
	// May refuses (with the reason) somebody who may not sign in with a username, as they have
	// rights over others. db may be a transaction. Nil allows any seat but owner and admin.
	May func(ctx context.Context, db *gorm.DB, workspaceID, userID string) error
}

var (
	mu    sync.RWMutex
	rules *Rules
)

// Use turns usernames on; nil turns them off.
func Use(r *Rules) {
	mu.Lock()
	rules = r
	mu.Unlock()
}

func current() *Rules {
	mu.RLock()
	defer mu.RUnlock()
	return rules
}

// On reports whether the host has usernames.
func On() bool { return current() != nil }

// Account is a username and where it stands; never its PIN.
type Account struct {
	UserID      string `json:"userId" gorm:"column:user_id"`
	WorkspaceID string `json:"-" gorm:"column:workspace_id"`
	Username    string `json:"username" gorm:"column:username"`
	PINHash     string `json:"-" gorm:"column:pin_hash"`
	// Given: the PIN is one that was given out, to be changed at the first sign-in.
	Given        bool       `json:"-" gorm:"column:pin_given"`
	PINExpiresAt *time.Time `json:"-" gorm:"column:pin_expires_at"`
	LastSignInAt *time.Time `json:"lastSignInAt,omitempty" gorm:"column:last_sign_in_at"`
	CreatedAt    time.Time  `json:"createdAt" gorm:"column:created_at"`
	// PIN is where its PIN stands (PIN* below).
	PIN string `json:"pin" gorm:"-"`
}

// Where a PIN stands.
const (
	PINNone    = "none"    // none given out yet
	PINGiven   = "given"   // given out, not used yet
	PINExpired = "expired" // given out and not used in time
	PINOwn     = "own"     // the person's own
)

func (a *Account) stand(now time.Time) {
	switch {
	case a.PINHash == "":
		a.PIN = PINNone
	case !a.Given:
		a.PIN = PINOwn
	case a.PINExpiresAt != nil && !now.Before(*a.PINExpiresAt):
		a.PIN = PINExpired
	default:
		a.PIN = PINGiven
	}
}

// Service works on identity's tables.
type Service struct {
	DB  *gorm.DB
	Now func() time.Time
}

// New returns a Service over db, which may be a transaction.
func New(db *gorm.DB) *Service { return &Service{DB: db} }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

var pattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*[a-z0-9]$`)

// Normal is a username as it is kept: small letters, no spaces around it.
func Normal(v string) (string, error) {
	v = strings.ToLower(norm.NFKC.String(strings.TrimSpace(v)))
	if len(v) < minLength || len(v) > maxLength || !pattern.MatchString(v) {
		return "", ErrInvalid
	}
	return v, nil
}

// FromName is a username made of a person's names (ada.okafor), or "" when nothing in them can be.
func FromName(names ...string) string {
	var parts []string
	for _, n := range names {
		for _, w := range strings.Fields(n) {
			w = strings.Map(func(r rune) rune {
				if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
					return r
				}
				return -1
			}, norm.NFKD.String(strings.ToLower(w)))
			if w != "" {
				parts = append(parts, w)
			}
		}
	}
	if len(parts) > 2 {
		parts = []string{parts[0], parts[len(parts)-1]}
	}
	v := strings.Join(parts, ".")
	if len(v) > maxLength-6 {
		v = strings.TrimRight(v[:maxLength-6], ".")
	}
	if len(v) < minLength {
		return ""
	}
	return v
}

// lock serialises the choice of usernames in one workspace until the transaction ends.
func lock(tx *gorm.DB, ws string) error {
	return tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?, 71))`, "username:"+ws).Error
}

// free is base, or base with the first number that makes it free. Call it under lock.
func free(tx *gorm.DB, ws, base string) (string, error) {
	if base == "" {
		base = fmt.Sprintf("user%05d", rand.IntN(100_000))
	}
	var taken []string
	if err := tx.Raw(`SELECT "username" FROM "IdentityUsernames" WHERE "workspace_id" = ? AND starts_with("username", ?)`, ws, base).Scan(&taken).Error; err != nil {
		return "", err
	}
	in := map[string]bool{}
	for _, t := range taken {
		in[t] = true
	}
	v := base
	for n := 2; in[v]; n++ {
		v = fmt.Sprintf("%s%d", base, n)
	}
	return v, nil
}

// NewAccount is a person to make an account for. Username is what to call it; "" makes one from Name.
type NewAccount struct {
	WorkspaceID, ClientID string
	// By is who makes it, and answers for the seat.
	By, Name, Username, Seat string
}

// Create makes an account with a username and a seat in the workspace, in tx. It has no PIN: nobody
// signs in with it until one is given out (GivePIN). The caller has checked that By may do this
// (org.CheckGrant) and gives the person teams and roles afterwards; the host's seat observer runs.
func (s *Service) Create(ctx context.Context, tx *gorm.DB, a NewAccount) (*Account, error) {
	name := strings.Join(strings.Fields(a.Name), " ")
	if name == "" || len([]rune(name)) > 255 {
		return nil, fmt.Errorf("%w: a person needs a name", org.ErrInvalid)
	}
	tx = tx.WithContext(ctx)
	if err := lock(tx, a.WorkspaceID); err != nil {
		return nil, err
	}
	un := a.Username
	var err error
	if strings.TrimSpace(un) == "" {
		if un, err = free(tx, a.WorkspaceID, FromName(name)); err != nil {
			return nil, err
		}
	} else if un, err = Normal(un); err != nil {
		return nil, err
	}
	if err := s.isFree(tx, a.WorkspaceID, un, ""); err != nil {
		return nil, err
	}
	now := s.now()
	out := &Account{UserID: uuid.NewString(), WorkspaceID: a.WorkspaceID, Username: un, CreatedAt: now, PIN: PINNone}
	// No address: "" is no email, and the index leaves it out.
	if err := tx.Exec(`INSERT INTO "IdentityUsers" ("id", "created_at", "updated_at", "name", "email", "type") VALUES (?, ?, ?, ?, '', ?)`, out.UserID, now, now, name, Type).Error; err != nil {
		return nil, err
	}
	if err := tx.Exec(`INSERT INTO "IdentityUsernames" ("user_id", "workspace_id", "username", "created_by", "created_at", "updated_at") VALUES (?, ?, ?, ?, ?, ?)`,
		out.UserID, a.WorkspaceID, un, a.By, now, now).Error; err != nil {
		return nil, err
	}
	return out, s.Seat(ctx, tx, a.ClientID, a.By, out.UserID, a.Seat)
}

func (s *Service) isFree(tx *gorm.DB, ws, un, self string) error {
	var n int64
	err := tx.Raw(`SELECT count(*) FROM "IdentityUsernames" WHERE "workspace_id" = ? AND "username" = ? AND "user_id" <> ?`, ws, un, self).Scan(&n).Error
	if err == nil && n > 0 {
		err = ErrTaken
	}
	return err
}

// Seat gives an account a seat in its workspace, when it is made or brought back after a removal.
// The PIN it had is gone: a new one is given out.
func (s *Service) Seat(ctx context.Context, tx *gorm.DB, clientID, by, userID, seat string) error {
	seat = strings.ToLower(strings.TrimSpace(seat))
	if seat == "owner" || seat == "admin" {
		return fmt.Errorf("%w: an %s needs an email address or a phone number to sign in with", org.ErrNotAllowed, seat)
	}
	a, err := s.Of(ctx, tx, userID)
	if err != nil {
		return err
	}
	tx = tx.WithContext(ctx)
	now := s.now()
	if err := tx.Exec(`UPDATE "IdentityUsernames" SET "pin_hash" = '', "pin_given" = false, "pin_expires_at" = NULL, "updated_at" = ? WHERE "user_id" = ?`, now, userID).Error; err != nil {
		return err
	}
	if in, err := org.New(tx).IsMember(ctx, a.WorkspaceID, userID); err != nil || in {
		return err
	}
	if err := tx.Exec(`INSERT INTO "IdentityUserClientWorkspaces" ("id", "created_at", "updated_at", "user_id", "client_id", "workspace_id", "status") VALUES (?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), now, now, userID, clientID, a.WorkspaceID, seat).Error; err != nil {
		return err
	}
	if err := org.ObserveSeat(ctx, tx, org.SeatChange{WorkspaceID: a.WorkspaceID, ActorID: by, UserID: userID, To: seat, Via: ViaUsername}); err != nil {
		return err
	}
	return s.may(ctx, tx, a.WorkspaceID, userID)
}

// ViaUsername is org.SeatChange.Via for a seat this package gives.
const ViaUsername = "username"

func (s *Service) may(ctx context.Context, db *gorm.DB, ws, userID string) error {
	seat, err := org.New(db).Seat(ctx, ws, userID)
	if err != nil {
		return err
	}
	if seat == "" || seat == "owner" || seat == "admin" {
		return fmt.Errorf("%w: this account cannot sign in with a username", org.ErrNotAllowed)
	}
	if r := current(); r != nil && r.May != nil {
		return r.May(ctx, db, ws, userID)
	}
	return nil
}

// Of is the username of an account, or ErrNotFound for one that has none.
func (s *Service) Of(ctx context.Context, db *gorm.DB, userID string) (*Account, error) {
	return s.one(ctx, db, `"user_id" = ?`, userID)
}

func (s *Service) one(ctx context.Context, db *gorm.DB, where string, args ...any) (*Account, error) {
	var a Account
	if err := db.WithContext(ctx).Raw(`SELECT * FROM "IdentityUsernames" WHERE `+where, args...).Scan(&a).Error; err != nil {
		return nil, err
	}
	if a.UserID == "" {
		return nil, ErrNotFound
	}
	a.stand(s.now())
	return &a, nil
}

// In lists the workspace's accounts among userIDs, or all of them when it is nil.
func (s *Service) In(ctx context.Context, ws string, userIDs []string) ([]Account, error) {
	q, args := `SELECT * FROM "IdentityUsernames" WHERE "workspace_id" = ?`, []any{ws}
	if userIDs != nil {
		q, args = q+` AND "user_id" IN ?`, append(args, append([]string{""}, userIDs...))
	}
	out := []Account{}
	err := s.DB.WithContext(ctx).Raw(q+` ORDER BY "username"`, args...).Scan(&out).Error
	for i := range out {
		out[i].stand(s.now())
	}
	return out, err
}

// Named finds the workspace's accounts by username (Normal).
func (s *Service) Named(ctx context.Context, ws string, names []string) ([]Account, error) {
	out := []Account{}
	err := s.DB.WithContext(ctx).Raw(`SELECT * FROM "IdentityUsernames" WHERE "workspace_id" = ? AND "username" IN ?`, ws, append([]string{""}, names...)).Scan(&out).Error
	for i := range out {
		out[i].stand(s.now())
	}
	return out, err
}

// Any reports whether the workspace has a username anyone could sign in with.
func (s *Service) Any(ctx context.Context, ws string) (bool, error) {
	var ok bool
	err := s.DB.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM "IdentityUsernames" WHERE "workspace_id" = ?)`, ws).Scan(&ok).Error
	return ok, err
}

// HeldBy finds anybody in ws who signs in with a username holds one of the roles, given to
// them, to a team of theirs or to a team above it ("" for nobody). A host asks it in its org.ChangeObserver, with
// the roles that manage something, and refuses the change.
func (s *Service) HeldBy(ctx context.Context, ws string, roleIDs []string) (string, error) {
	if len(roleIDs) == 0 {
		return "", nil
	}
	var id string
	err := s.DB.WithContext(ctx).Raw(`WITH RECURSIVE held AS (
			SELECT "subject_type", "subject_id" FROM "IdentityRoleAssignments" WHERE "workspace_id" = ? AND "role_id" IN ?
		), teams AS (
			SELECT t."id" FROM "IdentityTeams" t JOIN held h ON h."subject_type" = 'team' AND h."subject_id" = t."id" WHERE t."workspace_id" = ?
			UNION
			SELECT t."id" FROM "IdentityTeams" t JOIN teams p ON t."parent_id" = p."id" WHERE t."workspace_id" = ?
		)
		SELECT n."user_id" FROM "IdentityUsernames" n WHERE n."workspace_id" = ?
			AND EXISTS (SELECT 1 FROM "IdentityUserClientWorkspaces" m WHERE m."user_id" = n."user_id" AND m."workspace_id" = n."workspace_id" AND m."deleted_at" IS NULL)
			AND (EXISTS (SELECT 1 FROM held WHERE "subject_type" = 'user' AND "subject_id" = n."user_id")
			OR EXISTS (SELECT 1 FROM "IdentityTeamMembers" m JOIN teams t ON t."id" = m."team_id" WHERE m."workspace_id" = n."workspace_id" AND m."user_id" = n."user_id")) LIMIT 1`,
		ws, roleIDs, ws, ws, ws).Scan(&id).Error
	return id, err
}

// Rename gives an account another username. Whoever is signed in stays so.
func (s *Service) Rename(ctx context.Context, tx *gorm.DB, ws, userID, name string) (*Account, error) {
	un, err := Normal(name)
	if err != nil {
		return nil, err
	}
	tx = tx.WithContext(ctx)
	if err := lock(tx, ws); err != nil {
		return nil, err
	}
	if err := s.isFree(tx, ws, un, userID); err != nil {
		return nil, err
	}
	if err := tx.Exec(`UPDATE "IdentityUsernames" SET "username" = ?, "updated_at" = ? WHERE "workspace_id" = ? AND "user_id" = ?`, un, s.now(), ws, userID).Error; err != nil {
		return nil, err
	}
	return s.one(ctx, tx, `"workspace_id" = ? AND "user_id" = ?`, ws, userID)
}

// Ready is a PIN made and hashed, for GivePIN: hashing is slow on purpose, so it is done before
// the transaction. PIN is what to show, once.
type Ready struct {
	UserID, Username, PIN string
	// IfStill, when set, gives the PIN only to somebody whose PIN is still the one Prepare saw
	// (ErrChanged): for a group, where whoever has just chosen their own keeps it.
	IfStill   bool
	hash, was string
}

// ErrChanged: the account's PIN is no longer the one that was to be replaced (Ready.IfStill).
var ErrChanged = errors.New("their PIN changed a moment ago")

// Prepare makes a PIN for an account, as Of, In or Named answered it.
func Prepare(a Account) (Ready, error) {
	pin, err := GeneratePIN(a.Username)
	if err != nil {
		return Ready{}, err
	}
	h, err := hashPIN(a.UserID, pin)
	return Ready{UserID: a.UserID, Username: a.Username, PIN: pin, hash: h, was: a.PINHash}, err
}

// GivePIN puts a new PIN in place of whatever the account had, in tx. The person's sessions end, the
// second factor they may have had goes too (their workspace gives them everything they sign in
// with), and the count of wrong tries starts again.
func (s *Service) GivePIN(ctx context.Context, tx *gorm.DB, ws string, r Ready) error {
	tx, now := tx.WithContext(ctx), s.now()
	res := tx.Exec(`UPDATE "IdentityUsernames" SET "pin_hash" = ?, "pin_given" = true, "pin_expires_at" = ?, "updated_at" = ?
		WHERE "workspace_id" = ? AND "user_id" = ? AND "username" = ? AND (NOT ? OR "pin_hash" = ?)`, r.hash, now.Add(GivenFor), now, ws, r.UserID, r.Username, r.IfStill, r.was)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		if a, err := s.Of(ctx, tx, r.UserID); err != nil {
			return err
		} else if r.IfStill && a.WorkspaceID == ws && a.Username == r.Username {
			return ErrChanged
		}
		return ErrNotFound
	}
	on, err := (&mfa.Service{DB: tx}).Enrolled(ctx, r.UserID)
	if err != nil {
		return err
	}
	if on {
		if err := mfa.Reset(ctx, tx, r.UserID); err != nil {
			return err
		}
	}
	if err := (&Limits{DB: tx}).Forget(ctx, ws, r.Username); err != nil {
		return err
	}
	return revocation.EndAll(ctx, tx, r.UserID, "pin_given")
}

// decoy is compared when there is no such username, so that the answer takes as long.
var decoy = sync.OnceValue(func() string { h, _ := hashPIN("", "decoy"); return h })

// Verify is the account a username and PIN sign in to, at its workspace's address, or ErrWrong. A
// PIN given out answers with Given set: the person chooses their own before anything else.
func (s *Service) Verify(ctx context.Context, ws, name, pin string) (*Account, error) {
	un, err := Normal(name)
	if err != nil {
		un = "" // no account has it
	}
	a, err := s.one(ctx, s.DB, `"workspace_id" = ? AND "username" = ?`, ws, un)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if a == nil || a.PINHash == "" {
		comparePIN("", pin, decoy())
		return nil, ErrWrong
	}
	if !comparePIN(a.UserID, pin, a.PINHash) || a.PIN == PINExpired {
		return nil, ErrWrong
	}
	if err := s.may(ctx, s.DB, ws, a.UserID); err != nil {
		if errors.Is(err, org.ErrNotAllowed) || errors.Is(err, org.ErrNotMember) {
			return nil, ErrWrong
		}
		return nil, err
	}
	return a, nil
}

// Matches reports whether pin is the account's.
func (a *Account) Matches(pin string) bool {
	return a.PINHash != "" && comparePIN(a.UserID, pin, a.PINHash)
}

// SetOwn makes pin the person's own in place of old, which must still be the one kept: of two
// changes from the same PIN, one is made.
func (s *Service) SetOwn(ctx context.Context, tx *gorm.DB, a *Account, pin string) error {
	if err := CheckPIN(pin, a.Username); err != nil {
		return err
	}
	if a.Matches(pin) {
		return pinError("use another than the one you have")
	}
	h, err := hashPIN(a.UserID, pin)
	if err != nil {
		return err
	}
	res := tx.WithContext(ctx).Exec(`UPDATE "IdentityUsernames" SET "pin_hash" = ?, "pin_given" = false, "pin_expires_at" = NULL, "updated_at" = ? WHERE "user_id" = ? AND "pin_hash" = ?`,
		h, s.now(), a.UserID, a.PINHash)
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNotFound
	}
	return res.Error
}

// SignedIn records a sign-in.
func (s *Service) SignedIn(ctx context.Context, userID string) error {
	return s.DB.WithContext(ctx).Exec(`UPDATE "IdentityUsernames" SET "last_sign_in_at" = ? WHERE "user_id" = ?`, s.now(), userID).Error
}

// Leave ends the username of an account that has another way to sign in now, in tx: it is an ordinary
// account from here on, with the same id and all it had. Its sessions end, as they were the
// workspace's to give. email is its address, proven to be the person's; "" when it is a phone
// number that they proved (phone.Claim).
func (s *Service) Leave(ctx context.Context, tx *gorm.DB, userID, email string) error {
	tx, now := tx.WithContext(ctx), s.now()
	res := tx.Exec(`DELETE FROM "IdentityUsernames" WHERE "user_id" = ?`, userID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	set, args := `"type" = 'phone', "phone" = (SELECT p."phone" FROM "IdentityPhones" p WHERE p."user_id" = "IdentityUsers"."id")`, []any{}
	if email != "" {
		var n int64
		if err := tx.Raw(`SELECT count(*) FROM "IdentityUsers" WHERE (lower("email") = ? OR lower("ref") = ?) AND "id" <> ?`, email, email, userID).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrAddressTaken
		}
		set, args = `"type" = 'email', "email" = ?, "ref" = ?`, []any{email, email}
	}
	if err := tx.Exec(`UPDATE "IdentityUsers" SET `+set+`, "updated_at" = ? WHERE "id" = ?`, append(args, now, userID)...).Error; err != nil {
		return err
	}
	return revocation.EndAll(ctx, tx, userID, "contact_added")
}

// ErrAddressTaken: the address signs in to another account.
var ErrAddressTaken = errors.New("that address belongs to another account")
