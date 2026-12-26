package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// waitEvery is the pause between two tries to connect, and tryFor how
	// long one may take.
	waitEvery = time.Second
	tryFor    = 5 * time.Second
	// cannotConnectNow is Postgres starting up or shutting down.
	cannotConnectNow = "57P03"
)

// WaitForPool is NewPool for a job that may start before it can reach
// Postgres, as a new pod can: it tries again for up to patience and tells
// failed why each try did not connect. A bad URL, or Postgres refusing the
// login, fails at once.
func WaitForPool(ctx context.Context, url string, patience time.Duration, failed func(error)) (*pgxpool.Pool, error) {
	deadline := time.Now().Add(patience)
	for {
		tryCtx, cancel := context.WithTimeout(ctx, tryFor)
		pool, err := NewPool(tryCtx, url)
		cancel()
		if err == nil {
			return pool, nil
		}
		if refused, ok := errors.AsType[*pgconn.PgError](err); ok && refused.Code != cannotConnectNow {
			return nil, err
		}
		if _, ok := errors.AsType[*pgconn.ParseConfigError](err); ok || time.Now().Add(waitEvery).After(deadline) {
			return nil, err
		}
		failed(err)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for postgres: %w", ctx.Err())
		case <-time.After(waitEvery):
		}
	}
}
