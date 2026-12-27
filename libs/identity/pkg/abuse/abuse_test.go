package abuse

import (
	"testing"
	"time"
)

func TestLockGrowsFromTheFifthFailureAndStopsAtAnHour(t *testing.T) {
	want := map[int]time.Duration{1: 0, 4: 0, 5: time.Minute, 6: 2 * time.Minute, 7: 4 * time.Minute, 11: 64 * time.Minute, 12: time.Hour, 40: time.Hour}
	for n, d := range want {
		if got := lockFor(n); got != min(d, time.Hour) {
			t.Errorf("lockFor(%d) = %v, want %v", n, got, min(d, time.Hour))
		}
	}
}

func TestTheAddressFactorScalesOnlyPerAddressLimits(t *testing.T) {
	t.Setenv(IPFactorEnv, "50")
	if got := (Limit{Max: 10, PerAddress: true}).max(); got != 500 {
		t.Errorf("per address = %d", got)
	}
	if got := (Limit{Max: 10}).max(); got != 10 {
		t.Errorf("per person = %d", got)
	}
	t.Setenv(IPFactorEnv, "0")
	if got := (Limit{Max: 10, PerAddress: true}).max(); got != 10 {
		t.Errorf("a factor below 1 = %d", got)
	}
}

func TestWaitIsWordedForPeople(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "a moment", 1500 * time.Millisecond: "2 seconds", time.Second: "1 second", 61 * time.Second: "2 minutes", time.Hour: "1 hour"} {
		if got := Wait(d); got != want {
			t.Errorf("Wait(%v) = %q, want %q", d, got, want)
		}
	}
	if RetryAfter(1500*time.Millisecond) != "2" || RetryAfter(0) != "1" {
		t.Error("Retry-After rounds up, at least 1")
	}
}
