package submission

import (
	"context"
	"errors"
	"testing"
)

func TestNotifyRunsHooksInOrderAndJoinsErrors(t *testing.T) {
	var got []string
	r1 := OnSubmit(func(_ context.Context, s Submission) error {
		got = append(got, "a:"+s.FormID)
		return errors.New("a failed")
	})
	r2 := OnSubmit(func(_ context.Context, s Submission) error { got = append(got, "b:"+s.FormID); return nil })
	err := Notify(context.Background(), Submission{FormID: "f1"})
	if len(got) != 2 || got[0] != "a:f1" || got[1] != "b:f1" {
		t.Fatalf("hooks ran %v, want a then b", got)
	}
	if err == nil || err.Error() != "a failed" {
		t.Fatalf("err = %v, want a failed", err)
	}
	r1()
	r2()
	got = nil
	if err := Notify(context.Background(), Submission{FormID: "f2"}); err != nil || len(got) != 0 {
		t.Fatalf("after removal: err %v, ran %v", err, got)
	}
}
