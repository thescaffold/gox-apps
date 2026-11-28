package app

import (
	"testing"
	"time"
)

// Finished jobs and their payloads must not be kept forever (Envelope W1.C).
func TestQueueConfig(t *testing.T) {
	c := queueConfig()
	if c.CleanupInterval != time.Hour || c.RetentionPeriod != 7*24*time.Hour {
		t.Fatalf("defaults = %v / %v", c.CleanupInterval, c.RetentionPeriod)
	}
	if c.PollInterval == 0 || c.DefaultRetryLimit == 0 {
		t.Fatal("the rest of the defaults were dropped")
	}
	t.Setenv("QUEUE_CLEANUP_INTERVAL", "10m")
	t.Setenv("QUEUE_RETENTION", "48h")
	c = queueConfig()
	if c.CleanupInterval != 10*time.Minute || c.RetentionPeriod != 48*time.Hour {
		t.Fatalf("overrides = %v / %v", c.CleanupInterval, c.RetentionPeriod)
	}
	t.Setenv("QUEUE_RETENTION", "nonsense")
	if c = queueConfig(); c.RetentionPeriod != 7*24*time.Hour {
		t.Fatalf("bad value = %v", c.RetentionPeriod)
	}
}
