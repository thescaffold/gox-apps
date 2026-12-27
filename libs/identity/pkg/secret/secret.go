// Package secret is identity's password rule and how a password is kept at rest.
//
// A password is 7 to 128 characters, on every path that sets one: sign-up, the
// reset flow, the signed-in change and an initial password's change. The
// sign-up screens hold the same rule.
//
// With IDENTITY_PASSWORD_STRICT=true the rule is stricter: 10 to 72
// characters, and not one on the offline list of breached passwords
// (pkg/secret/breached). Nothing else changes: passwords already set keep
// working, and the stricter rule applies the next time one is set.
//
// Passwords are bcrypt-hashed (core/security). bcrypt reads at most 72 bytes
// and the pinned golang.org/x/crypto refuses a longer input, which a 128-character
// password can be (128 ASCII characters, or fewer beyond ASCII). So a password
// longer than 72 bytes is first reduced to the base64 of its SHA-256 (44 bytes)
// and that is bcrypt-hashed: every character counts, nothing is cut off. A
// password of 72 bytes or fewer is hashed as it is, exactly as before, so every
// stored hash still verifies (none can come from a longer input: bcrypt refused it).
package secret

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/thescaffold/gox-apps/libs/identity/pkg/secret/breached"
	"github.com/thescaffold/gox-packages/libs/core/security"
)

// The length a password must have, in characters.
const (
	Min = 7
	Max = 128
)

// StrictEnv turns on the stricter rule: StrictMin to StrictMax characters and
// not a breached password.
const (
	StrictEnv = "IDENTITY_PASSWORD_STRICT"
	StrictMin = 10
	StrictMax = 72
)

// The codes Refusal answers, which the routes return with a 400.
const (
	CodeLength   = "secret_length"
	CodeBreached = "secret_breached"
)

// bcryptMax is the most bytes bcrypt reads.
const bcryptMax = 72

// Strict reports whether the stricter rule is on.
func Strict() bool { return strings.EqualFold(strings.TrimSpace(os.Getenv(StrictEnv)), "true") }

// Lengths is the shortest and longest password the rule in force allows, in characters.
func Lengths() (min, max int) {
	if Strict() {
		return StrictMin, StrictMax
	}
	return Min, Max
}

// Refusal is why a password breaks the rule in force: a code (CodeLength or
// CodeBreached) and a message for the person, both "" when it keeps the rule.
func Refusal(s string) (code, message string) {
	lo, hi := Lengths()
	if n := utf8.RuneCountInString(s); n < lo || n > hi {
		return CodeLength, fmt.Sprintf("use %d to %d characters", lo, hi)
	}
	if Strict() && breached.Contains(s) {
		return CodeBreached, "this password has appeared in a data breach; choose another"
	}
	return "", ""
}

// Problem is the message for a password outside the rule ("" when it is inside).
func Problem(s string) string {
	_, message := Refusal(s)
	return message
}

// input is what bcrypt is given for s.
func input(s string) string {
	if len(s) <= bcryptMax {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Hash is the at-rest form of password s.
func Hash(s string) (string, error) {
	return security.Hash(input(s))
}

// Compare reports whether s is the password hashed.
func Compare(s, hashed string) bool {
	return security.Compare(input(s), hashed)
}
