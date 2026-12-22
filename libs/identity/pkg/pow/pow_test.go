package pow

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var key = []byte("0123456789abcdef0123456789abcdef")

func TestASolvedChallengeVerifiesAndNothingElseDoes(t *testing.T) {
	t.Setenv(BitsEnv, "12")
	now := time.Now()
	ch, bits, exp, err := Issue(key, now)
	if err != nil || bits != 12 || !exp.After(now) {
		t.Fatalf("issue: %v %d %v", err, bits, exp)
	}
	sol := Solve(ch)
	if got, err := Verify(key, ch, sol, now); err != nil || !got.Equal(exp) {
		t.Fatalf("verify: %v %v", got, err)
	}
	cases := map[string]struct {
		key            []byte
		challenge, sol string
		at             time.Time
		want           error
	}{
		"no solution":    {key, ch, "", now, ErrMissing},
		"wrong solution": {key, ch, sol + "x", now, ErrUnsolved},
		"other key":      {[]byte("another key another key another k"), ch, sol, now, ErrInvalid},
		"easier claimed": {key, strings.Replace(ch, "v1.12.", "v1.1.", 1), sol, now, ErrInvalid},
		"expired":        {key, ch, sol, exp, ErrExpired},
		"garbage":        {key, "nonsense", sol, now, ErrInvalid},
	}
	for name, c := range cases {
		if _, err := Verify(c.key, c.challenge, c.sol, c.at); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestZeroBitsCountsAcrossBytes(t *testing.T) {
	for b, want := range map[string]int{"\x80": 0, "\x01": 7, "\x00\x40": 9, "\x00\x00": 16} {
		if got := zeroBits([]byte(b)); got != want {
			t.Errorf("zeroBits(%q) = %d, want %d", b, got, want)
		}
	}
}

func TestDifficultyDefaultsAndIsBounded(t *testing.T) {
	t.Setenv(BitsEnv, "")
	if Bits() != 16 {
		t.Errorf("default %d", Bits())
	}
	t.Setenv(BitsEnv, "99")
	if Bits() != 28 {
		t.Errorf("bounded %d", Bits())
	}
}

func TestRequiredOnlyWhenSetTrue(t *testing.T) {
	for v, want := range map[string]bool{"": false, "false": false, "true": true, "TRUE": true} {
		t.Setenv(RequiredEnv, v)
		if Required() != want {
			t.Errorf("%s=%q: Required() = %v", RequiredEnv, v, !want)
		}
	}
}
