// Package secret is identity's password rule and how a password is kept at rest.
//
// A password is 7 to 128 characters, on every path that sets one: sign-up, the
// reset flow and the signed-in change. The sign-up screens hold the same rule.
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
	"unicode/utf8"

	"github.com/thescaffold/gox-packages/libs/core/security"
)

// The length a password must have, in characters.
const (
	Min = 7
	Max = 128
)

// bcryptMax is the most bytes bcrypt reads.
const bcryptMax = 72

// Problem is the message for a password outside the rule ("" when it is inside).
func Problem(s string) string {
	if n := utf8.RuneCountInString(s); n < Min || n > Max {
		return fmt.Sprintf("use %d to %d characters", Min, Max)
	}
	return ""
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
