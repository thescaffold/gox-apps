// Package export is a person's data export. Identity owns asking for one: a
// fresh second factor when the person has one, a single-use download link
// valid for 24 hours, a notice and the audit row (IdentityExports). The
// archive is built only when the link is opened, by the host (SetBuilder),
// from every part's data, and streamed: no copy is kept.
package export

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// TTL is how long a download link works.
const TTL = 24 * time.Hour

// ErrGone is a link that is unknown, expired or already used. The three are
// not told apart.
var ErrGone = errors.New("export: this download link has expired or was already used")

// Builder writes userID's whole archive (a zip) to w.
type Builder func(ctx context.Context, userID string, w io.Writer) error

var hook struct {
	mu sync.RWMutex
	b  Builder
}

// SetBuilder installs the host's archive builder.
func SetBuilder(b Builder) {
	hook.mu.Lock()
	hook.b = b
	hook.mu.Unlock()
}

// Available reports whether an archive can be built at all.
func Available() bool {
	hook.mu.RLock()
	defer hook.mu.RUnlock()
	return hook.b != nil
}

// Build writes userID's archive to w.
func Build(ctx context.Context, userID string, w io.Writer) error {
	hook.mu.RLock()
	b := hook.b
	hook.mu.RUnlock()
	if b == nil {
		return errors.New("export: no archive builder")
	}
	return b(ctx, userID, w)
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Create records a new export for userID, asked from ip, and returns its
// download token (shown once; only its hash is kept) and when it expires.
func Create(ctx context.Context, db *gorm.DB, userID, ip string, now time.Time) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := now.Add(TTL)
	err := db.WithContext(ctx).Exec(`INSERT INTO "IdentityExports" ("id", "user_id", "token_hash", "created_at", "created_ip", "expires_at")
		VALUES (?, ?, ?, ?, ?, ?)`, uuid.NewString(), userID, hash(token), now, clip(ip), expires).Error
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

// Redeem uses token once, from ip, and returns whose export it is. A second
// use, an expired link and an unknown one are all ErrGone.
func Redeem(ctx context.Context, db *gorm.DB, token, ip string, now time.Time) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", ErrGone
	}
	var userID string
	err := db.WithContext(ctx).Raw(`UPDATE "IdentityExports" SET "downloaded_at" = ?, "downloaded_ip" = ?
		WHERE "token_hash" = ? AND "downloaded_at" IS NULL AND "expires_at" > ?
		RETURNING "user_id"`, now, clip(ip), hash(token), now).Scan(&userID).Error
	if err != nil {
		return "", err
	}
	if userID == "" {
		return "", ErrGone
	}
	// A closed or erased account exports nothing.
	var n int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM "IdentityUsers" u WHERE u."id" = ? AND u."deleted_at" IS NULL
		AND NOT EXISTS (SELECT 1 FROM "IdentityAttributes" a WHERE a."user_id" = u."id" AND a."key" = 'closed_at' AND a."deleted_at" IS NULL)`, userID).Scan(&n).Error; err != nil {
		return "", err
	}
	if n == 0 {
		return "", ErrGone
	}
	return userID, nil
}

// Record is one export as the person sees it in their history.
type Record struct {
	ID           string     `json:"id"`
	CreatedAt    time.Time  `json:"createdAt"`
	ExpiresAt    time.Time  `json:"expiresAt"`
	DownloadedAt *time.Time `json:"downloadedAt,omitempty"`
}

// History is userID's exports, newest first.
func History(ctx context.Context, db *gorm.DB, userID string, limit int) ([]Record, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var out []Record
	err := db.WithContext(ctx).Raw(`SELECT "id", "created_at", "expires_at", "downloaded_at" FROM "IdentityExports"
		WHERE "user_id" = ? ORDER BY "created_at" DESC LIMIT ?`, userID, limit).Scan(&out).Error
	return out, err
}

func clip(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}
