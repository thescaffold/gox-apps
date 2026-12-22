package secret

import (
	"strings"
	"testing"

	"github.com/thescaffold/gox-packages/libs/core/security"
)

func TestProblem(t *testing.T) {
	for _, c := range []struct {
		s  string
		ok bool
	}{
		{"short", false},
		{"seven77", true},
		{strings.Repeat("a", 21), true},
		{strings.Repeat("a", 22), true},
		{strings.Repeat("a", 128), true},
		{strings.Repeat("a", 129), false},
		// characters, not bytes: 128 four-byte characters are 512 bytes and still allowed
		{strings.Repeat("😀", 128), true},
		{strings.Repeat("😀", 6), false},
	} {
		if got := Problem(c.s) == ""; got != c.ok {
			t.Errorf("Problem(%d chars, %d bytes) ok = %v, want %v", len([]rune(c.s)), len(c.s), got, c.ok)
		}
	}
	if Problem("x") != "use 7 to 128 characters" {
		t.Errorf("message = %q", Problem("x"))
	}
}

func TestLongPasswordsHashAndEveryCharacterCounts(t *testing.T) {
	long := strings.Repeat("p", 127) + "1" // 128 bytes: past bcrypt's 72
	h, err := Hash(long)
	if err != nil {
		t.Fatalf("hash of a 128-character password: %v", err)
	}
	if !Compare(long, h) {
		t.Fatal("the 128-character password does not verify")
	}
	// bcrypt alone would see only the first 72 bytes; the last character must still count
	if Compare(strings.Repeat("p", 127)+"2", h) {
		t.Fatal("a password differing only after byte 72 verifies")
	}
	if Compare(strings.Repeat("p", 72), h) {
		t.Fatal("the first 72 bytes alone verify")
	}
	multi := strings.Repeat("é", 128) // 256 bytes
	hm, err := Hash(multi)
	if err != nil || !Compare(multi, hm) {
		t.Fatalf("128 two-byte characters: %v", err)
	}
}

func TestShortPasswordsKeepTheirOldHashes(t *testing.T) {
	// a hash made before this package (security.Hash of the password itself) still verifies
	for _, p := range []string{"seven77", "correct horse battery staple", strings.Repeat("x", 72)} {
		old, err := security.Hash(p)
		if err != nil {
			t.Fatal(err)
		}
		if !Compare(p, old) {
			t.Fatalf("an existing hash of %d bytes no longer verifies", len(p))
		}
		h, err := Hash(p)
		if err != nil || !security.Compare(p, h) {
			t.Fatalf("a %d-byte password is not hashed as it is: %v", len(p), err)
		}
	}
}

func TestStrictRule(t *testing.T) {
	t.Setenv(StrictEnv, "")
	if code, _ := Refusal("1234567890"); code != "" {
		t.Fatalf("off by default: a breached password is refused (%q)", code)
	}
	if lo, hi := Lengths(); lo != Min || hi != Max {
		t.Fatalf("default lengths %d..%d", lo, hi)
	}

	t.Setenv(StrictEnv, "true")
	if lo, hi := Lengths(); lo != StrictMin || hi != StrictMax {
		t.Fatalf("strict lengths %d..%d", lo, hi)
	}
	for _, c := range []struct {
		s    string
		code string
	}{
		{"ninechars", CodeLength},
		{strings.Repeat("x", 73), CodeLength},
		{strings.Repeat("x", 72), ""},
		{strings.Repeat("é", 10), ""}, // characters, not bytes
		{"1234567890", CodeBreached},
		{"QWERTYUIOP", CodeBreached}, // case is no way round the list
		{"plum horse sideways 42", ""},
	} {
		if code, msg := Refusal(c.s); code != c.code || (code == "") != (msg == "") || Problem(c.s) != msg {
			t.Errorf("Refusal(%q) = %q %q, want code %q", c.s, code, msg, c.code)
		}
	}
	if Problem("x") != "use 10 to 72 characters" {
		t.Errorf("strict message = %q", Problem("x"))
	}
}
