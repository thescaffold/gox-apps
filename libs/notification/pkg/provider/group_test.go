package provider

import "testing"

func TestGroupName(t *testing.T) {
	for _, c := range []struct{ group, app, want string }{
		{"octopus", "Octopus App", "octopus"},
		{"", "origine", "origine"},
		{" ", "", ""},
	} {
		t.Setenv("GROUP_NAME", c.group)
		t.Setenv("APP_NAME", c.app)
		if got := GroupName(); got != c.want {
			t.Fatalf("GROUP_NAME=%q APP_NAME=%q: got %q, want %q", c.group, c.app, got, c.want)
		}
	}
}
