package username

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/thescaffold/gox-apps/libs/identity/pkg/tokenstore"
	"github.com/thescaffold/gox-packages/libs/core/security"
)

const (
	// PINLength is how long a PIN given out is; a person's own may be longer.
	PINLength = 6
	pinMax    = 12
	// PINKeyEnv is a secret the hash of every PIN is keyed with, IDENTITY_TOKEN_KEY when unset. Six
	// digits are guessed in no time by whoever holds their hash: with the key kept out of the
	// database, a copy of the database alone gives no PIN away. Changing it makes every PIN useless
	// until a new one is given out.
	PINKeyEnv = "IDENTITY_PIN_KEY"
)

// ErrPIN is a PIN the rule refuses; the error says why.
var ErrPIN = errors.New("choose another PIN")

func pinError(why string) error { return fmt.Errorf("%w: %s", ErrPIN, why) }

// CheckPIN refuses a PIN that is too short, or among the first anyone would try.
func CheckPIN(pin, name string) error {
	if len(pin) < PINLength || len(pin) > pinMax || strings.ContainsFunc(pin, func(r rune) bool { return r < '0' || r > '9' }) {
		return pinError(fmt.Sprintf("use %d to %d digits", PINLength, pinMax))
	}
	if obvious(pin) || (len(pin) >= PINLength && strings.Contains(digits(name), pin)) {
		return pinError("this one is easy to guess")
	}
	if date(pin) {
		return pinError("a date, such as a birthday, is easy to guess")
	}
	return nil
}

// date reports whether pin reads as a day, month and year in any usual order: a birthday is what
// people who know each other try first.
func date(pin string) bool {
	layouts := map[int][]string{6: {"020106", "010206", "060102"}, 8: {"02012006", "01022006", "20060102"}}[len(pin)]
	return slices.ContainsFunc(layouts, func(l string) bool {
		t, err := time.Parse(l, pin)
		return err == nil && (len(pin) == 6 || (t.Year() >= 1900 && t.Year() < 2100))
	})
}

func digits(s string) string {
	return strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, s)
}

// obvious: one digit or a short group repeated, a run up or down, a mirror image, few different
// digits, or two runs side by side (123321, 456123).
func obvious(pin string) bool {
	n := len(pin)
	for size := 1; size <= n/2; size++ {
		if n%size == 0 && strings.Repeat(pin[:size], n/size) == pin {
			return true
		}
	}
	seen := map[byte]bool{}
	for i := range n {
		seen[pin[i]] = true
	}
	if len(seen) < 3 {
		return true
	}
	mirror := true
	for i := range n / 2 {
		mirror = mirror && pin[i] == pin[n-1-i]
	}
	if mirror {
		return true
	}
	// The steps between digits: the same all along is a run, by one or by two (135791, 246802).
	breaks := 0
	for i := 2; i < n; i++ {
		if (pin[i]-pin[i-1]+10)%10 != (pin[i-1]-pin[i-2]+10)%10 {
			breaks++
		}
	}
	// Two breaks are two runs side by side: 123456 has none, 123789 and 111222 have two.
	return breaks <= 2
}

// GeneratePIN makes a PIN to give out.
func GeneratePIN(name string) (string, error) {
	limit := big.NewInt(1_000_000)
	for {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		if pin := fmt.Sprintf("%06d", n.Int64()); CheckPIN(pin, name) == nil {
			return pin, nil
		}
	}
}

const keyed = "k1:"

func pinKey() string {
	if k := os.Getenv(PINKeyEnv); k != "" {
		return k
	}
	return tokenstore.Key()
}

// input is what bcrypt is given: the PIN of one account, keyed.
func input(key, userID, pin string) string {
	m := hmac.New(sha256.New, []byte("identity:pin:"+key))
	m.Write([]byte(userID + "|" + pin))
	return hex.EncodeToString(m.Sum(nil))
}

func hashPIN(userID, pin string) (string, error) {
	key := pinKey()
	h, err := security.Hash(input(key, userID, pin))
	if err == nil && key != "" {
		h = keyed + h
	}
	return h, err
}

func comparePIN(userID, pin, hashed string) bool {
	key := ""
	if rest, ok := strings.CutPrefix(hashed, keyed); ok {
		key, hashed = pinKey(), rest
	}
	return security.Compare(input(key, userID, pin), hashed)
}
