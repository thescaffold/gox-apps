package auth

import "testing"

func TestPublicBaseURL(t *testing.T) {
	cases := []struct {
		name                           string
		public, guard, base, port, out string
	}{
		{name: "public wins", public: "https://app.example.com/", guard: "https://guard.example.com/x", out: "https://app.example.com"},
		{name: "guard origin", guard: "https://guard.example.com/guard/signin", base: "https://b.example.com", out: "https://guard.example.com"},
		{name: "base url", base: "https://b.example.com/", out: "https://b.example.com"},
		{name: "local port", port: "7311", out: "http://localhost:7311"},
		{name: "nothing set", out: "http://localhost"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PUBLIC_BASE_URL", c.public)
			t.Setenv("GUARD_BASE_URL", c.guard)
			t.Setenv("BASE_URL", c.base)
			t.Setenv("PORT", c.port)
			if got := publicBaseURL(); got != c.out {
				t.Fatalf("publicBaseURL() = %q, want %q", got, c.out)
			}
		})
	}
}
