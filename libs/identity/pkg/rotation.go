package pkg

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/thescaffold/gox-apps/libs/identity/app/token"
	"github.com/thescaffold/gox-apps/libs/identity/pkg/tokenstore"
	"github.com/thescaffold/gox-packages/libs/core/auth"
)

// RotationEnv turns refresh-token rotation on: POST /refresh spends the token
// it is given and answers a new one.
const RotationEnv = "IDENTITY_REFRESH_ROTATION"

// RefreshIdleEnv is how many days a refresh token may go unused before it is
// refused, with rotation on (default 14).
const RefreshIdleEnv = "IDENTITY_REFRESH_IDLE_DAYS"

// Rotation reports whether IDENTITY_REFRESH_ROTATION is true.
func Rotation() bool { return strings.EqualFold(strings.TrimSpace(os.Getenv(RotationEnv)), "true") }

// RefreshIdle is IDENTITY_REFRESH_IDLE_DAYS as a duration.
func RefreshIdle() time.Duration {
	if d, err := strconv.Atoi(strings.TrimSpace(os.Getenv(RefreshIdleEnv))); err == nil && d > 0 {
		return time.Duration(d) * 24 * time.Hour
	}
	return 14 * 24 * time.Hour
}

// ErrRefreshReused says a refresh token that was already exchanged came back:
// someone else may hold a copy, so every token of its sign-in has been revoked.
var ErrRefreshReused = errors.New("refresh token reused")

// recordRefresh stores a refresh token's hash, its family and its absolute end.
func (s *AuthService) recordRefresh(userID, clientID, refresh, family string, expiresAt time.Time) {
	now := time.Now().UTC()
	_ = s.tokenEntity.Insert(&token.Token{
		UserId: userID, ClientId: clientID, Type: tokenTypeRefresh,
		Token: tokenstore.HashRefresh(refresh), ExpiresAt: &expiresAt, Family: &family, LastUsedAt: &now,
	})
}

func (s *AuthService) endFamily(family, id string) {
	s.db.DB.Exec(`DELETE FROM "IdentityTokens" WHERE "type" = ? AND ("family" = ? OR "id" = ?)`, tokenTypeRefresh, family, id)
}

// RotateRefresh exchanges a refresh token for a new one of the same sign-in.
// The old one is spent; presenting it again revokes every token of its family,
// the new one included (ErrRefreshReused). A token unused for idle, or past the
// absolute end of its sign-in, is refused; the new one keeps that end.
func (s *AuthService) RotateRefresh(refreshToken string, idle time.Duration) (string, error) {
	claims, err := auth.Verify(refreshToken, s.jwtSecret())
	if err != nil {
		return "", errors.New("invalid or expired token")
	}
	rec, err := s.tokenEntity.First(`"token" = ? AND "type" = ?`, tokenstore.HashRefresh(refreshToken), tokenTypeRefresh)
	if err != nil || rec == nil {
		return "", errors.New("token revoked")
	}
	now := time.Now().UTC()
	family := rec.Id
	if rec.Family != nil && *rec.Family != "" {
		family = *rec.Family
	}
	if rec.UsedAt != nil {
		s.endFamily(family, rec.Id)
		return "", ErrRefreshReused
	}
	if rec.ExpiresAt == nil || !now.Before(*rec.ExpiresAt) {
		return "", errors.New("token expired")
	}
	last := rec.CreatedAt
	if rec.LastUsedAt != nil {
		last = rec.LastUsedAt
	}
	if last != nil && now.Sub(*last) >= idle {
		return "", errors.New("token idle")
	}
	// Spend it first, and only if no one else just did: a race is a reuse.
	res := s.db.DB.Exec(`UPDATE "IdentityTokens" SET "used_at" = ? WHERE "id" = ? AND "used_at" IS NULL`, now, rec.Id)
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected == 0 {
		s.endFamily(family, rec.Id)
		return "", ErrRefreshReused
	}
	claims["jti"] = uuid.NewString()
	next, err := auth.Sign(claims, s.jwtSecret(), rec.ExpiresAt.Sub(now))
	if err != nil {
		return "", err
	}
	s.recordRefresh(rec.UserId, rec.ClientId, next, family, *rec.ExpiresAt)
	return next, nil
}
