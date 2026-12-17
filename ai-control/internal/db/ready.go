package db

import (
	"context"
	"time"
)

// WaitReady absorbs transient network policy delays before migration.
func (s Store) WaitReady(ctx context.Context) error {
	return waitReady(ctx, s.PingContext, 10, 3*time.Second, 2*time.Second)
}

func waitReady(ctx context.Context, ping func(context.Context) error, attempts int, timeout, backoff time.Duration) error {
	for i := 1; ; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt, cancel := context.WithTimeout(ctx, timeout)
		err := ping(attempt)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || i >= attempts {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
	}
}
