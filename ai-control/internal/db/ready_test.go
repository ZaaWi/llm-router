package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWaitReady(t *testing.T) {
	transient := errors.New("transient")
	for _, tc := range []struct {
		success, calls int
		want           error
	}{{2, 2, nil}, {4, 3, transient}} {
		calls := 0
		err := waitReady(t.Context(), func(ctx context.Context) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("unbounded ping")
			}
			calls++
			if calls == tc.success {
				return nil
			}
			return transient
		}, 3, time.Second, 0)
		if calls != tc.calls || err != tc.want {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	calls := 0
	ping := func(context.Context) error { calls++; return transient }
	for range 2 {
		if err := waitReady(ctx, ping, 3, time.Second, time.Second); err != context.DeadlineExceeded || calls != 1 {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	}
}
