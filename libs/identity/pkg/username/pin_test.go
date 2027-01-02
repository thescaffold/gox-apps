package username

import (
	"errors"
	"testing"
)

func TestPIN_TheRule(t *testing.T) {
	for _, bad := range []string{"", "12345", "1234567890123", "12a456", "１２３４５６", "111111", "123456", "654321", "121212", "123123", "112233", "123321", "456123", "135791", "111222", "100000", "240611", "25122014"} {
		if err := CheckPIN(bad, "ada"); !errors.Is(err, ErrPIN) {
			t.Errorf("%q is allowed: %v", bad, err)
		}
	}
	for _, good := range []string{"739205", "918374", "8402957361", "61839274"} {
		if err := CheckPIN(good, "ada"); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	if CheckPIN("739205", "cf.739205") == nil {
		t.Error("a PIN that is in the username is allowed")
	}
	seen := map[string]bool{}
	for range 500 {
		pin, err := GeneratePIN("ada")
		if err != nil || CheckPIN(pin, "ada") != nil || len(pin) != PINLength {
			t.Fatalf("made %q: %v", pin, err)
		}
		seen[pin] = true
	}
	if len(seen) < 490 {
		t.Fatalf("500 PINs, %d different", len(seen))
	}
}

func TestPIN_TheHashIsKeyedAndOneAccounts(t *testing.T) {
	t.Setenv(PINKeyEnv, "a secret kept out of the database")
	h, err := hashPIN("u1", "739205")
	if err != nil || !comparePIN("u1", "739205", h) || comparePIN("u1", "739206", h) || comparePIN("u2", "739205", h) {
		t.Fatalf("hash: %v", err)
	}
	t.Setenv(PINKeyEnv, "another")
	if comparePIN("u1", "739205", h) {
		t.Fatal("the key does not count")
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{" Ada.Okafor ": "ada.okafor", "0587": "0587", "a-b_c": "a-b_c"} {
		if got, err := Normal(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "ab", ".ada", "ada.", "ada okafor", "ada@school.ng", "адаа"} {
		if _, err := Normal(bad); err == nil {
			t.Errorf("%q is allowed", bad)
		}
	}
	for in, want := range map[string]string{"Ada Okafor": "ada.okafor", "Adaézé Ngọzi  Okafor-Bello": "adaeze.okaforbello", "李 明": "", "Bo": ""} {
		if got := FromName(in); got != want {
			t.Errorf("%q makes %q, want %q", in, got, want)
		}
	}
}
