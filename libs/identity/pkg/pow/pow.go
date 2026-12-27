// Package pow is identity's self-hosted proof of work: no third-party captcha.
// A sign-up form asks for a challenge (POST /pow/challenge), the browser finds a
// solution, and the solution goes with the request that starts a sign-up or
// sends a sign-in code. Identity asks for one only when IDENTITY_POW_REQUIRED
// is true (Required).
//
// A challenge is "v1.<bits>.<expires unix>.<nonce>.<mac>": the server signs it,
// so it needs no storage until it is used. A solution is any string s for
// which SHA-256(challenge + ":" + s) starts with <bits> zero bits. One solved
// challenge is spent by one request.
package pow

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"time"
)

// RequiredEnv makes identity ask for a solved challenge.
const RequiredEnv = "IDENTITY_POW_REQUIRED"

// Required reports whether IDENTITY_POW_REQUIRED is true.
func Required() bool { return strings.EqualFold(strings.TrimSpace(os.Getenv(RequiredEnv)), "true") }

// BitsEnv sets the difficulty in leading zero bits (default 16: about 65,000
// hashes on average, well under a second in a browser).
const BitsEnv = "IDENTITY_POW_BITS"

const (
	defaultBits = 16
	maxBits     = 28
	// TTL is how long a challenge can be solved and used.
	TTL = 10 * time.Minute
)

// Errors a caller can match.
var (
	ErrMissing  = errors.New("solve the sign-up check first")
	ErrInvalid  = errors.New("the sign-up check is not valid; get a new one")
	ErrSpent    = errors.New("the sign-up check was used already; get a new one")
	ErrExpired  = errors.New("the sign-up check has expired; get a new one")
	ErrUnsolved = errors.New("the sign-up check is not solved")
)

// Bits is the difficulty in use.
func Bits() int {
	b, err := strconv.Atoi(os.Getenv(BitsEnv))
	if err != nil || b < 1 {
		return defaultBits
	}
	return min(b, maxBits)
}

func mac(key []byte, body string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}

// Issue makes a challenge signed with key.
func Issue(key []byte, now time.Time) (challenge string, difficulty int, expires time.Time, err error) {
	nonce := make([]byte, 16)
	if _, err = rand.Read(nonce); err != nil {
		return "", 0, time.Time{}, err
	}
	difficulty, expires = Bits(), now.Add(TTL).UTC().Truncate(time.Second)
	body := fmt.Sprintf("v1.%d.%d.%s", difficulty, expires.Unix(), base64.RawURLEncoding.EncodeToString(nonce))
	return body + "." + mac(key, body), difficulty, expires, nil
}

// zeroBits counts the leading zero bits of b.
func zeroBits(b []byte) int {
	n := 0
	for _, x := range b {
		if x == 0 {
			n += 8
			continue
		}
		return n + bits.LeadingZeros8(x)
	}
	return n
}

// Solved reports whether solution solves challenge at difficulty.
func Solved(challenge, solution string, difficulty int) bool {
	sum := sha256.Sum256([]byte(challenge + ":" + solution))
	return zeroBits(sum[:]) >= difficulty
}

// Verify checks that challenge was issued with key, has not expired and is
// solved by solution. It returns when the challenge expires, which is how
// long its use must be remembered.
func Verify(key []byte, challenge, solution string, now time.Time) (time.Time, error) {
	if challenge == "" || solution == "" {
		return time.Time{}, ErrMissing
	}
	i := strings.LastIndexByte(challenge, '.')
	if i < 0 {
		return time.Time{}, ErrInvalid
	}
	body, sig := challenge[:i], challenge[i+1:]
	if !hmac.Equal([]byte(sig), []byte(mac(key, body))) {
		return time.Time{}, ErrInvalid
	}
	parts := strings.Split(body, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return time.Time{}, ErrInvalid
	}
	difficulty, err1 := strconv.Atoi(parts[1])
	exp, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil {
		return time.Time{}, ErrInvalid
	}
	expires := time.Unix(exp, 0).UTC()
	if !now.Before(expires) {
		return time.Time{}, ErrExpired
	}
	if len(solution) > 64 || !Solved(challenge, solution, difficulty) {
		return time.Time{}, ErrUnsolved
	}
	return expires, nil
}

// Hash names a challenge in storage.
func Hash(challenge string) string {
	sum := sha256.Sum256([]byte(challenge))
	return hex.EncodeToString(sum[:])
}

// Solve finds a solution by counting up: what a browser does, in Go (tests
// and native clients).
func Solve(challenge string) string {
	parts := strings.Split(challenge, ".")
	difficulty := defaultBits
	if len(parts) == 5 {
		if d, err := strconv.Atoi(parts[1]); err == nil {
			difficulty = d
		}
	}
	for n := 0; ; n++ {
		s := strconv.FormatInt(int64(n), 36)
		if Solved(challenge, s, difficulty) {
			return s
		}
	}
}
