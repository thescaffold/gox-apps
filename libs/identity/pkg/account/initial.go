// Package account makes accounts on someone's behalf with an initial password, which the
// person changes at their first sign-in (Origine's reseller edition, D-372, D-395).
//
// A product's administrator (a reseller's API) creates the account and hands the address and
// the initial password over itself; the password is returned once and kept only as its hash.
// While an account carries AttrChangeRequired, signing in with the password issues no session:
// POST /login answers 403 with the code CodeChangeRequired and a change ticket, and POST
// /secret/initial takes the ticket and a new password, clears the flag and signs the person in.
// A reset issues a new initial password and sets the flag again.
package account

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	identityattribute "github.com/thescaffold/gox-apps/libs/identity/app/attribute"
	identityuser "github.com/thescaffold/gox-apps/libs/identity/app/user"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/secret"
)

const (
	// AttrChangeRequired is the attribute (IdentityAttributes.key) on an account whose password
	// is an initial one.
	AttrChangeRequired = "password_change_required"
	// CodeChangeRequired is the error code sign-in answers with while it is set.
	CodeChangeRequired = "password_change_required"
	// TicketTTL is how long a change ticket lasts.
	TicketTTL = 15 * time.Minute
	// passwordLength and alphabet: 20 characters without look-alikes (0/O, 1/l/I), about 115 bits.
	passwordLength = 20
	alphabet       = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	ErrNotFound    = errors.New("account: no such account")
	ErrEmailTaken  = errors.New("account: an account with this address exists")
	ErrInvalidMail = errors.New("account: not an email address")
	ErrTicket      = errors.New("account: the change ticket is not valid or has expired")
)

// Service works on identity's tables directly, as pkg/org does.
type Service struct{ DB *gorm.DB }

// New returns a Service over db.
func New(db *gorm.DB) *Service { return &Service{DB: db} }

// Generate makes an initial password.
func Generate() (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(alphabet)))
	for i := 0; i < passwordLength; i++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(alphabet[n.Int64()])
	}
	return b.String(), nil
}

func normalEmail(email string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndex(e, "@")
	if at < 1 || at == len(e)-1 || strings.ContainsAny(e, " \t\r\n") || len(e) > 255 {
		return "", ErrInvalidMail
	}
	return e, nil
}

// CreateWithInitialPassword makes an account for email with a new initial password, returned
// once. An address that already has an account is refused (ErrEmailTaken): the caller adds that
// account to its organization instead.
func (s *Service) CreateWithInitialPassword(ctx context.Context, name, email string) (userID, password string, err error) {
	e, err := normalEmail(email)
	if err != nil {
		return "", "", err
	}
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 255 {
		return "", "", fmt.Errorf("account: a name is 1-255 characters")
	}
	if password, err = Generate(); err != nil {
		return "", "", err
	}
	hashed, err := secret.Hash(password)
	if err != nil {
		return "", "", err
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&identityuser.User{}).Where(`lower("email") = ? OR lower("ref") = ?`, e, e).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrEmailTaken
		}
		ref, typ := e, "email"
		u := &identityuser.User{Name: name, Email: e, Ref: &ref, Type: &typ, Secret: &hashed}
		if err := tx.Create(u).Error; err != nil {
			return err
		}
		userID = u.Id
		return setRequired(tx, u.Id)
	})
	if err != nil {
		return "", "", err
	}
	return userID, password, nil
}

// ResetToInitialPassword gives an account a new initial password, returned once, and sets the
// flag again. The caller signs the account out of its sessions.
func (s *Service) ResetToInitialPassword(ctx context.Context, userID string) (string, error) {
	password, err := Generate()
	if err != nil {
		return "", err
	}
	hashed, err := secret.Hash(password)
	if err != nil {
		return "", err
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&identityuser.User{}).Where(`"id" = ?`, userID).Update("secret", hashed)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return setRequired(tx, userID)
	})
	if err != nil {
		return "", err
	}
	return password, nil
}

func setRequired(tx *gorm.DB, userID string) error {
	var n int64
	if err := tx.Model(&identityattribute.Attribute{}).Where(`"user_id" = ? AND "key" = ?`, userID, AttrChangeRequired).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	v := time.Now().UTC().Format(time.RFC3339)
	return tx.Create(&identityattribute.Attribute{UserId: userID, Key: AttrChangeRequired, Value: &v}).Error
}

// ChangeRequired reports whether the account's password is an initial one.
func (s *Service) ChangeRequired(ctx context.Context, userID string) (bool, error) {
	var n int64
	err := s.DB.WithContext(ctx).Model(&identityattribute.Attribute{}).Where(`"user_id" = ? AND "key" = ?`, userID, AttrChangeRequired).Count(&n).Error
	return n > 0, err
}

// SetPassword replaces an initial password with the person's own and clears the flag.
func (s *Service) SetPassword(ctx context.Context, userID, password string) error {
	hashed, err := secret.Hash(password)
	if err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&identityuser.User{}).Where(`"id" = ?`, userID).Update("secret", hashed).Error; err != nil {
			return err
		}
		return tx.Unscoped().Where(`"user_id" = ? AND "key" = ?`, userID, AttrChangeRequired).Delete(&identityattribute.Attribute{}).Error
	})
}

// --- change tickets -------------------------------------------------------------------------

// Fingerprint ties a ticket to the password hash it was issued for, so a ticket stops working
// once the password changes (it is used once).
func Fingerprint(secretHash string) string {
	s := sha256.Sum256([]byte(secretHash))
	return hex.EncodeToString(s[:12])
}

// Ticket is a change ticket: who, for which app, until when, for which password, signed with key.
func Ticket(key, userID, clientID, secretHash string, now time.Time) string {
	payload := strings.Join([]string{userID, clientID, strconv.FormatInt(now.Add(TicketTTL).Unix(), 10), Fingerprint(secretHash)}, "|")
	m := hmac.New(sha256.New, []byte("account-ticket:"+key))
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// ParseTicket checks a ticket's signature and expiry and returns what it names.
func ParseTicket(key, ticket string, now time.Time) (userID, clientID, fingerprint string, err error) {
	p, sig, ok := strings.Cut(ticket, ".")
	if !ok {
		return "", "", "", ErrTicket
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p)
	got, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil {
		return "", "", "", ErrTicket
	}
	m := hmac.New(sha256.New, []byte("account-ticket:"+key))
	m.Write(payload)
	if !hmac.Equal(got, m.Sum(nil)) {
		return "", "", "", ErrTicket
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 4 {
		return "", "", "", ErrTicket
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || now.Unix() > exp {
		return "", "", "", ErrTicket
	}
	return parts[0], parts[1], parts[3], nil
}
