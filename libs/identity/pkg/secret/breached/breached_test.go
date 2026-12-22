package breached

import "testing"

func TestTheListLoadsAndMatches(t *testing.T) {
	if n := Count(); n < 150000 {
		t.Fatalf("the list has %d entries; the embedded file did not load", n)
	}
	for p, want := range map[string]bool{
		"1234567890":             true,
		"qwertyuiop":             true,
		"QWERTYUIOP":             true, // case is no way round it
		"plum horse sideways 42": false,
		"":                       false,
	} {
		if got := Contains(p); got != want {
			t.Errorf("Contains(%q) = %v, want %v", p, got, want)
		}
	}
}
