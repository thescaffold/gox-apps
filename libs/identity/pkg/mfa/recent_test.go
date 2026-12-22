package mfa

import (
	"testing"
	"time"
)

func TestRecent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fresh := map[string]any{"auth_time": float64(now.Add(-2 * time.Minute).Unix()), "amr": []any{"otp"}}
	stale := map[string]any{"auth_time": float64(now.Add(-10 * time.Minute).Unix()), "amr": []any{"otp"}}
	key := map[string]any{"auth_time": now.Add(-time.Minute).Unix(), "amr": []string{"webauthn"}}
	cases := []struct {
		name   string
		claims map[string]any
		amr    []string
		want   bool
	}{
		{"fresh, any method", fresh, nil, true},
		{"fresh, an authenticator app asked", fresh, []string{"otp"}, true},
		{"fresh, a key asked", fresh, []string{"webauthn"}, false},
		{"stale", stale, nil, false},
		{"a key, from a token built in Go", key, []string{"webauthn"}, true},
		{"no second step", map[string]any{"sub": "u"}, nil, false},
		{"in the future", map[string]any{"auth_time": float64(now.Add(time.Hour).Unix())}, nil, false},
	}
	for _, c := range cases {
		if got := Recent(c.claims, 5*time.Minute, now, c.amr...); got != c.want {
			t.Errorf("%s: Recent = %v, want %v", c.name, got, c.want)
		}
	}
}
