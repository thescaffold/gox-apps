package app

import "testing"

func TestConsumesJobs(t *testing.T) {
	t.Cleanup(func() { consumeNoJobs.Store(false) })
	for _, v := range []string{"", "on", "true"} {
		t.Setenv("QUEUE_WORKERS", v)
		if !ConsumesJobs() {
			t.Fatalf("QUEUE_WORKERS=%q: want workers", v)
		}
	}
	for _, v := range []string{"off", "OFF", "false", "0"} {
		t.Setenv("QUEUE_WORKERS", v)
		if ConsumesJobs() {
			t.Fatalf("QUEUE_WORKERS=%q: want no workers", v)
		}
	}
	t.Setenv("QUEUE_WORKERS", "")
	ConsumeNoJobs()
	if ConsumesJobs() {
		t.Fatal("ConsumeNoJobs: want no workers")
	}
}
