// Package invitation brings people into a workspace (PRD PLT-03): an email
// invitation with a role, accepted once by that address, or the workspace's
// shareable link, accepted by anyone signed in. Both expire after a week and
// can be revoked. Only an owner or admin invites, never above their own role
// (org.CheckGrant). The host may refuse a join (SetJoinGuard: a plan's seat
// limit) inside the accepting transaction, and refuse email invitations before
// they are sent (SetInviteGuard: no seat left for them).
//
// An email invitation's token is kept only as a hash. The link's token is
// sealed (IDENTITY_TOKEN_KEY) so owners and admins can copy it again.
package invitation

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/thescaffold/gox-apps/libs/identity/pkg/org"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/tokenstore"
)

// Kinds.
const (
	KindEmail = "email"
	KindLink  = "link"
)

// TTL is how long an invitation stays open.
const TTL = 7 * 24 * time.Hour

// MaxPerRequest caps how many addresses one request invites.
const MaxPerRequest = 50

// Errors a caller can match.
var (
	ErrNotFound    = errors.New("this invitation is not valid")
	ErrExpired     = errors.New("this invitation has expired; ask for a new one")
	ErrUsed        = errors.New("this invitation has already been used")
	ErrWrongPerson = errors.New("this invitation is for another email address; sign in with that address")
	ErrInvalid     = errors.New("enter one or more email addresses")
	ErrTooMany     = errors.New("invite at most 50 people at a time")
)

// Invitation is one invitation.
type Invitation struct {
	ID          string `gorm:"column:id;primaryKey" json:"id"`
	WorkspaceID string `gorm:"column:workspace_id" json:"workspaceId"`
	ClientID    string `gorm:"column:client_id" json:"-"`
	Kind        string `gorm:"column:kind" json:"kind"`
	Email       string `gorm:"column:email" json:"email,omitempty"`
	Seat        string `gorm:"column:seat" json:"role"`
	// Roles are given with the seat when the invitation is accepted.
	Roles       []RoleGrant `gorm:"column:roles;serializer:json" json:"roles"`
	TokenHash   string      `gorm:"column:token_hash" json:"-"`
	TokenSealed *string     `gorm:"column:token_sealed" json:"-"`
	InvitedBy   string      `gorm:"column:invited_by" json:"invitedBy"`
	Uses        int         `gorm:"column:uses" json:"uses"`
	CreatedAt   time.Time   `gorm:"column:created_at" json:"createdAt"`
	ExpiresAt   time.Time   `gorm:"column:expires_at" json:"expiresAt"`
	AcceptedAt  *time.Time  `gorm:"column:accepted_at" json:"acceptedAt,omitempty"`
	AcceptedBy  *string     `gorm:"column:accepted_by" json:"-"`
	RevokedAt   *time.Time  `gorm:"column:revoked_at" json:"-"`
}

func (Invitation) TableName() string { return "IdentityInvitations" }

// Sent is a new invitation and the token its link carries (shown once).
type Sent struct {
	Invitation Invitation
	Token      string
}

// Event is a change a host may record (an audit log, a notification).
type Event struct {
	Action      string // invitation.send, invitation.link, invitation.revoke, invitation.accept
	WorkspaceID string
	ActorID     string // who invited, revoked or accepted
	Invitation  Invitation
	// Skipped are the roles an accepted invitation carried that could no longer be given.
	Skipped []RoleGrant
}

var (
	mu       sync.RWMutex
	observer func(context.Context, Event)
	guard    func(tx *gorm.DB, workspaceID, seat string) error
	invGuard func(tx *gorm.DB, workspaceID string, emails []string) error
)

// SetInviteGuard registers the host's check before email invitations are sent
// to emails (the addresses not yet in the workspace; an open invitation to one
// of them is replaced, not added). It runs inside the inviting transaction; its
// error refuses them all. A shareable link is not checked here: SetJoinGuard is.
func SetInviteGuard(f func(tx *gorm.DB, workspaceID string, emails []string) error) {
	mu.Lock()
	invGuard = f
	mu.Unlock()
}

// SetObserver registers the host's recorder (nil turns it off).
func SetObserver(f func(context.Context, Event)) { mu.Lock(); observer = f; mu.Unlock() }

// SetJoinGuard registers the host's check before someone joins with seat (a
// seat limit). It runs inside the accepting transaction; its error refuses the join.
func SetJoinGuard(f func(tx *gorm.DB, workspaceID, seat string) error) {
	mu.Lock()
	guard = f
	mu.Unlock()
}

func emit(ctx context.Context, e Event) {
	mu.RLock()
	f := observer
	mu.RUnlock()
	if f != nil {
		f(ctx, e)
	}
}

func joinGuard() func(tx *gorm.DB, workspaceID, seat string) error {
	mu.RLock()
	defer mu.RUnlock()
	return guard
}

// URL is the address an invitation's token opens: PUBLIC_BASE_URL (else
// APP_URL, else BASE_URL) + /invite/ + token.
func URL(token string) string {
	base := ""
	for _, k := range []string{"PUBLIC_BASE_URL", "APP_URL", "BASE_URL"} {
		if v := strings.TrimRight(strings.TrimSpace(os.Getenv(k)), "/"); v != "" {
			base = v
			break
		}
	}
	return base + "/invite/" + token
}

// Service is the store and the rules. Now and Key are seams for tests.
type Service struct {
	DB  *gorm.DB
	Now func() time.Time
	Key func() string
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) key() string {
	if s.Key != nil {
		return s.Key()
	}
	return tokenstore.Key()
}

func newToken() (string, string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	t := base64.RawURLEncoding.EncodeToString(b)
	return t, hashToken(t), nil
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte("identity-invitation:" + t))
	return hex.EncodeToString(sum[:])
}

func normalizeEmails(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
			e := strings.ToLower(strings.TrimSpace(part))
			if e == "" {
				continue
			}
			a, err := mail.ParseAddress(e)
			if err != nil || a.Address != e || !strings.Contains(e[strings.LastIndex(e, "@"):], ".") {
				return nil, fmt.Errorf("%w: %q is not an email address", ErrInvalid, part)
			}
			if !seen[e] {
				seen[e] = true
				out = append(out, e)
			}
		}
	}
	if len(out) == 0 {
		return nil, ErrInvalid
	}
	if len(out) > MaxPerRequest {
		return nil, ErrTooMany
	}
	return out, nil
}

// Invite sends email invitations with seat, acting as actorID. Addresses
// already in the workspace are skipped (returned in members); an address
// with an open invitation gets a fresh one in its place.
func (s *Service) Invite(ctx context.Context, ws, clientID, actorID string, emails []string, seat string) (sent []Sent, members []string, err error) {
	return s.InviteWith(ctx, ws, clientID, actorID, emails, seat, nil)
}

// InviteWith is Invite with roles, given when the invitation is accepted. actorID must be able to
// give each of them now (org.CheckAssign), and still then.
func (s *Service) InviteWith(ctx context.Context, ws, clientID, actorID string, emails []string, seat string, roles []RoleGrant) (sent []Sent, members []string, err error) {
	seat = strings.ToLower(strings.TrimSpace(seat))
	if err := org.New(s.DB).CheckGrant(ctx, ws, actorID, seat); err != nil {
		return nil, nil, err
	}
	list, err := normalizeEmails(emails)
	if err != nil {
		return nil, nil, err
	}
	if roles, err = s.checkRoles(ctx, ws, actorID, roles); err != nil {
		return nil, nil, err
	}
	var in []string
	if err := s.DB.WithContext(ctx).Raw(`SELECT lower(u."email") FROM "IdentityUserClientWorkspaces" m
		JOIN "IdentityUsers" u ON u."id" = m."user_id"
		WHERE m."workspace_id" = ? AND m."deleted_at" IS NULL AND lower(u."email") IN ?`, ws, list).Scan(&in).Error; err != nil {
		return nil, nil, err
	}
	isMember := map[string]bool{}
	for _, e := range in {
		isMember[e] = true
	}
	now := s.now()
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		mu.RLock()
		ig := invGuard
		mu.RUnlock()
		if ig != nil {
			var fresh []string
			for _, e := range list {
				if !isMember[e] {
					fresh = append(fresh, e)
				}
			}
			if len(fresh) > 0 {
				if err := ig(tx, ws, fresh); err != nil {
					return err
				}
			}
		}
		for _, e := range list {
			if isMember[e] {
				members = append(members, e)
				continue
			}
			if err := tx.Model(&Invitation{}).Where(`"workspace_id" = ? AND "kind" = ? AND "email" = ? AND "accepted_at" IS NULL AND "revoked_at" IS NULL`, ws, KindEmail, e).
				Update("revoked_at", now).Error; err != nil {
				return err
			}
			tok, h, err := newToken()
			if err != nil {
				return err
			}
			inv := Invitation{ID: uuid.NewString(), WorkspaceID: ws, ClientID: clientID, Kind: KindEmail, Email: e, Seat: seat, Roles: roles,
				TokenHash: h, InvitedBy: actorID, CreatedAt: now, ExpiresAt: now.Add(TTL)}
			if err := tx.Create(&inv).Error; err != nil {
				return err
			}
			sent = append(sent, Sent{Invitation: inv, Token: tok})
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, x := range sent {
		emit(ctx, Event{Action: "invitation.send", WorkspaceID: ws, ActorID: actorID, Invitation: x.Invitation})
	}
	return sent, members, nil
}

// CheckRoom answers the host's check (SetInviteGuard) for emails, addresses not yet in the workspace,
// without inviting anyone: a host that plans many invitations asks before it starts. Each invitation
// is still checked when it is sent.
func (s *Service) CheckRoom(ctx context.Context, ws string, emails []string) error {
	mu.RLock()
	ig := invGuard
	mu.RUnlock()
	if ig == nil || len(emails) == 0 {
		return nil
	}
	return ig(s.DB.WithContext(ctx), ws, emails)
}

// ErrHasOwner: InviteFirstOwner is only for a workspace nobody owns yet.
var ErrHasOwner = errors.New("this workspace already has an owner")

// InviteFirstOwner invites email to own ws, a workspace that has no owner yet, on the host's own
// authority (account.CreateWorkspaceWithoutOwner makes one). by names who set the workspace up, for
// the record: they need no seat in it and get none. An open owner invitation is replaced. Once the
// workspace has an owner it answers ErrHasOwner, and owners invite with Invite.
func (s *Service) InviteFirstOwner(ctx context.Context, ws, clientID, by, email string) (Sent, error) {
	list, err := normalizeEmails([]string{email})
	if err != nil {
		return Sent{}, err
	}
	if len(list) != 1 {
		return Sent{}, ErrInvalid
	}
	tok, h, err := newToken()
	if err != nil {
		return Sent{}, err
	}
	now := s.now()
	inv := Invitation{ID: uuid.NewString(), WorkspaceID: ws, ClientID: clientID, Kind: KindEmail, Email: list[0], Seat: "owner", Roles: []RoleGrant{},
		TokenHash: h, InvitedBy: by, CreatedAt: now, ExpiresAt: now.Add(TTL)}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The workspace row is locked, so two calls at once leave one open invitation.
		var id string
		if err := tx.Raw(`SELECT "id" FROM "IdentityWorkspaces" WHERE "id" = ? AND "deleted_at" IS NULL FOR UPDATE`, ws).Scan(&id).Error; err != nil {
			return err
		}
		if id == "" {
			return ErrNotFound
		}
		var n int64
		if err := tx.Table(`"IdentityUserClientWorkspaces"`).Where(`"workspace_id" = ? AND "deleted_at" IS NULL AND lower("status") = 'owner'`, ws).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrHasOwner
		}
		if err := tx.Model(&Invitation{}).Where(`"workspace_id" = ? AND "kind" = ? AND lower("seat") = 'owner' AND "accepted_at" IS NULL AND "revoked_at" IS NULL`, ws, KindEmail).
			Update("revoked_at", now).Error; err != nil {
			return err
		}
		return tx.Create(&inv).Error
	})
	if err != nil {
		return Sent{}, err
	}
	emit(ctx, Event{Action: "invitation.send", WorkspaceID: ws, ActorID: by, Invitation: inv})
	return Sent{Invitation: inv, Token: tok}, nil
}

// Link makes the workspace's shareable link for seat, replacing any earlier one.
func (s *Service) Link(ctx context.Context, ws, clientID, actorID, seat string) (Sent, error) {
	seat = strings.ToLower(strings.TrimSpace(seat))
	if seat == "" {
		seat = "member"
		for _, r := range org.SeatRoles() {
			if r == "developer" {
				seat = r
			}
		}
	}
	if err := org.New(s.DB).CheckGrant(ctx, ws, actorID, seat); err != nil {
		return Sent{}, err
	}
	tok, h, err := newToken()
	if err != nil {
		return Sent{}, err
	}
	sealed, err := tokenstore.SealProviderToken(tok, s.key())
	if err != nil {
		return Sent{}, err
	}
	now := s.now()
	inv := Invitation{ID: uuid.NewString(), WorkspaceID: ws, ClientID: clientID, Kind: KindLink, Seat: seat, Roles: []RoleGrant{},
		TokenHash: h, TokenSealed: &sealed, InvitedBy: actorID, CreatedAt: now, ExpiresAt: now.Add(TTL)}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Invitation{}).Where(`"workspace_id" = ? AND "kind" = ? AND "revoked_at" IS NULL`, ws, KindLink).
			Update("revoked_at", now).Error; err != nil {
			return err
		}
		return tx.Create(&inv).Error
	})
	if err != nil {
		return Sent{}, err
	}
	emit(ctx, Event{Action: "invitation.link", WorkspaceID: ws, ActorID: actorID, Invitation: inv})
	return Sent{Invitation: inv, Token: tok}, nil
}

func (s *Service) admin(ctx context.Context, ws, actorID string) error {
	ok, err := org.New(s.DB).Allowed(ctx, ws, actorID, org.ManageMembers)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: only an owner or admin can see and change invitations", org.ErrNotAllowed)
	}
	return nil
}

// Open lists the workspace's open invitations (owners and admins), with the
// current link's token when there is one.
func (s *Service) Open(ctx context.Context, ws, actorID string) (emails []Invitation, link *Sent, err error) {
	if err := s.admin(ctx, ws, actorID); err != nil {
		return nil, nil, err
	}
	var all []Invitation
	if err := s.DB.WithContext(ctx).Where(`"workspace_id" = ? AND "revoked_at" IS NULL AND "accepted_at" IS NULL AND "expires_at" > ?`, ws, s.now()).
		Order(`"created_at" DESC`).Find(&all).Error; err != nil {
		return nil, nil, err
	}
	emails = []Invitation{}
	for _, inv := range all {
		if inv.Roles, err = s.Named(ctx, ws, inv.Roles); err != nil {
			return nil, nil, err
		}
		if inv.Kind == KindEmail {
			emails = append(emails, inv)
			continue
		}
		if link == nil && inv.TokenSealed != nil {
			if tok, err := tokenstore.OpenProviderToken(*inv.TokenSealed, s.key()); err == nil {
				link = &Sent{Invitation: inv, Token: tok}
			}
		}
	}
	return emails, link, nil
}

// EndedFor is how long Ended goes on listing an invitation after it expired.
const EndedFor = 30 * 24 * time.Hour

// Ended lists the email invitations that expired in the last EndedFor without an answer (owners and
// admins), the latest first, so they can be sent again. One that was sent again, was revoked, or
// whose address is in the workspace by now is left out.
func (s *Service) Ended(ctx context.Context, ws, actorID string) ([]Invitation, error) {
	if err := s.admin(ctx, ws, actorID); err != nil {
		return nil, err
	}
	now, out := s.now(), []Invitation{}
	err := s.DB.WithContext(ctx).Where(`"workspace_id" = ? AND "kind" = ? AND "revoked_at" IS NULL AND "accepted_at" IS NULL AND "expires_at" <= ? AND "expires_at" > ?`, ws, KindEmail, now, now.Add(-EndedFor)).
		Where(`NOT EXISTS (SELECT 1 FROM "IdentityUserClientWorkspaces" m JOIN "IdentityUsers" u ON u."id" = m."user_id"
			WHERE m."workspace_id" = ? AND m."deleted_at" IS NULL AND u."deleted_at" IS NULL AND lower(u."email") = "IdentityInvitations"."email")`, ws).
		Order(`"expires_at" DESC`).Find(&out).Error
	for i := 0; err == nil && i < len(out); i++ {
		out[i].Roles, err = s.Named(ctx, ws, out[i].Roles)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Revoke closes an invitation (owners and admins).
func (s *Service) Revoke(ctx context.Context, ws, actorID, id string) error {
	if err := s.admin(ctx, ws, actorID); err != nil {
		return err
	}
	var inv Invitation
	if err := s.DB.WithContext(ctx).Where(`"id" = ? AND "workspace_id" = ?`, id, ws).Take(&inv).Error; err != nil {
		return ErrNotFound
	}
	if err := s.DB.WithContext(ctx).Model(&Invitation{}).Where(`"id" = ? AND "revoked_at" IS NULL`, id).Update("revoked_at", s.now()).Error; err != nil {
		return err
	}
	emit(ctx, Event{Action: "invitation.revoke", WorkspaceID: ws, ActorID: actorID, Invitation: inv})
	return nil
}

// Preview is what the invitation screen shows before someone accepts.
type Preview struct {
	Kind          string    `json:"kind"`
	Email         string    `json:"email,omitempty"`
	Role          string    `json:"role"`
	WorkspaceID   string    `json:"workspaceId"`
	WorkspaceName string    `json:"workspaceName"`
	Handle        string    `json:"handle,omitempty"`
	InviterName   string    `json:"inviterName"`
	ExpiresAt     time.Time `json:"expiresAt"`
	// Roles are the roles that come with it, by name.
	Roles []RoleGrant `json:"roles"`
	// HasAccount: the invited address has an account to sign in with (email invitations only,
	// whose token went to that address and nowhere else).
	HasAccount *bool `json:"hasAccount,omitempty"`
}

func (s *Service) find(ctx context.Context, tx *gorm.DB, token string, lock bool) (Invitation, error) {
	var inv Invitation
	q := tx.WithContext(ctx).Where(`"token_hash" = ?`, hashToken(strings.TrimSpace(token)))
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.Take(&inv).Error; err != nil {
		return Invitation{}, ErrNotFound
	}
	if inv.RevokedAt != nil {
		return Invitation{}, ErrNotFound
	}
	if inv.Kind == KindEmail && inv.AcceptedAt != nil {
		return Invitation{}, ErrUsed
	}
	if !s.now().Before(inv.ExpiresAt) {
		return Invitation{}, ErrExpired
	}
	return inv, nil
}

// Look returns the preview for token (no sign-in needed: the token is the
// secret).
func (s *Service) Look(ctx context.Context, token string) (Preview, error) {
	inv, err := s.find(ctx, s.DB, token, false)
	if err != nil {
		return Preview{}, err
	}
	var row struct {
		Name   string
		Handle *string
	}
	_ = s.DB.WithContext(ctx).Raw(`SELECT "name", "handle" FROM "IdentityWorkspaces" WHERE "id" = ?`, inv.WorkspaceID).Scan(&row).Error
	var inviter string
	_ = s.DB.WithContext(ctx).Raw(`SELECT "name" FROM "IdentityUsers" WHERE "id" = ?`, inv.InvitedBy).Scan(&inviter).Error
	p := Preview{Kind: inv.Kind, Email: inv.Email, Role: inv.Seat, WorkspaceID: inv.WorkspaceID, WorkspaceName: row.Name, InviterName: inviter, ExpiresAt: inv.ExpiresAt}
	if row.Handle != nil {
		p.Handle = *row.Handle
	}
	if p.Roles, err = s.Named(ctx, inv.WorkspaceID, inv.Roles); err != nil {
		return Preview{}, err
	}
	if inv.Kind == KindEmail {
		has, err := hasAccount(s.DB.WithContext(ctx), inv.Email)
		if err != nil {
			return Preview{}, err
		}
		p.HasAccount = &has
	}
	return p, nil
}

// Accept joins userID (whose address is email) to the invitation's workspace
// with its role and returns the workspace. Someone already in the workspace
// keeps their seat; the invitation is still used up. The membership is recorded
// under the invitation's client; AcceptAs records it under the client the person
// signs in with.
func (s *Service) Accept(ctx context.Context, token, userID, email string) (string, error) {
	return s.AcceptAs(ctx, token, userID, email, "")
}

// AcceptAs is Accept with the client the person accepts from: the membership is
// recorded under clientID, so the organization is listed where they sign in (an
// invitation sent from one client and accepted in another). With clientID ""
// the invitation's client is used.
func (s *Service) AcceptAs(ctx context.Context, token, userID, email, clientID string) (string, error) {
	return s.accept(ctx, s.byToken(token), clientID, func(_ *gorm.DB, inv Invitation) (string, error) {
		if inv.Kind == KindEmail && !strings.EqualFold(strings.TrimSpace(email), inv.Email) {
			return "", ErrWrongPerson
		}
		return userID, nil
	})
}

// AcceptNew accepts an email invitation for someone with no account yet: create makes one for the
// invited address and returns its id, inside the accepting transaction, so there is an account if
// and only if it joined. The token proves the address: it was sent there and is kept only as a hash.
func (s *Service) AcceptNew(ctx context.Context, token, clientID string, create func(tx *gorm.DB, email string) (string, error)) (string, error) {
	return s.accept(ctx, s.byToken(token), clientID, func(tx *gorm.DB, inv Invitation) (string, error) {
		if inv.Kind != KindEmail {
			return "", ErrNeedsAccount
		}
		has, err := hasAccount(tx, inv.Email)
		if err != nil {
			return "", err
		}
		if has {
			return "", ErrHasAccount
		}
		return create(tx, inv.Email)
	})
}

// finder reads and locks the invitation being accepted, or says why it cannot be.
type finder func(ctx context.Context, tx *gorm.DB) (Invitation, error)

func (s *Service) byToken(token string) finder {
	return func(ctx context.Context, tx *gorm.DB) (Invitation, error) { return s.find(ctx, tx, token, true) }
}

// OpenFor reports whether email has an open invitation to ws (an address-bound one: a shareable
// link invites nobody in particular).
func (s *Service) OpenFor(ctx context.Context, ws, email string) (bool, error) {
	_, err := s.openFor(ws, email, false)(ctx, s.DB)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) openFor(ws, email string, lock bool) finder {
	return func(ctx context.Context, tx *gorm.DB) (Invitation, error) {
		var inv Invitation
		q := tx.WithContext(ctx).Where(`"workspace_id" = ? AND "kind" = ? AND lower("email") = lower(?) AND "accepted_at" IS NULL AND "revoked_at" IS NULL AND "expires_at" > ?`,
			ws, KindEmail, strings.TrimSpace(email), s.now()).Order(`"created_at" DESC`)
		if lock {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		err := q.Take(&inv).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Invitation{}, ErrNotFound
		}
		return inv, err
	}
}

// AcceptFor accepts email's open invitation to ws for userID, without its token: for a host that
// has proven the address another way (the workspace's own single sign-on). ErrNotFound when there
// is none.
func (s *Service) AcceptFor(ctx context.Context, ws, userID, email, clientID string) error {
	_, err := s.accept(ctx, s.openFor(ws, email, true), clientID, func(*gorm.DB, Invitation) (string, error) { return userID, nil })
	return err
}

func (s *Service) accept(ctx context.Context, find finder, clientID string, who func(tx *gorm.DB, inv Invitation) (string, error)) (string, error) {
	var ws, userID string
	var accepted Invitation
	var skipped []RoleGrant
	var done []func()
	joined := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inv, err := find(ctx, tx)
		if err != nil {
			return err
		}
		if userID, err = who(tx, inv); err != nil {
			return err
		}
		ws, accepted = inv.WorkspaceID, inv
		var n int64
		if err := tx.Table(`"IdentityUserClientWorkspaces"`).Where(`"workspace_id" = ? AND "user_id" = ? AND "deleted_at" IS NULL`, ws, userID).Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			if g := joinGuard(); g != nil {
				if err := g(tx, ws, inv.Seat); err != nil {
					return err
				}
			}
			now := s.now()
			client := clientID
			if client == "" {
				client = inv.ClientID
			}
			if err := tx.Exec(`INSERT INTO "IdentityUserClientWorkspaces" ("id", "created_at", "updated_at", "user_id", "client_id", "workspace_id", "status")
				VALUES (?, ?, ?, ?, ?, ?, ?)`, uuid.NewString(), now, now, userID, client, ws, inv.Seat).Error; err != nil {
				return err
			}
			// The seat was granted by whoever sent the invitation (the host's seat observer).
			by := inv.InvitedBy
			if by == "" {
				by = userID
			}
			if err := org.ObserveSeat(ctx, tx, org.SeatChange{WorkspaceID: ws, ActorID: by, UserID: userID, To: strings.ToLower(inv.Seat), Via: org.ViaInvitation}); err != nil {
				return err
			}
			joined = true
		}
		if done, skipped, err = s.giveRoles(ctx, tx, inv, userID); err != nil {
			return err
		}
		upd := map[string]any{"uses": gorm.Expr(`"uses" + 1`)}
		if inv.Kind == KindEmail {
			upd["accepted_at"], upd["accepted_by"] = s.now(), userID
		}
		return tx.Model(&Invitation{}).Where(`"id" = ?`, inv.ID).Updates(upd).Error
	})
	if err != nil {
		return "", err
	}
	for _, f := range done {
		f()
	}
	if joined {
		emit(ctx, Event{Action: "invitation.accept", WorkspaceID: ws, ActorID: userID, Invitation: accepted, Skipped: skipped})
	}
	return ws, nil
}
