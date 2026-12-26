package postgres_test

import (
	"io"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// A database that is not reachable at first is waited for, with each failed
// try told.
func TestWaitForPoolConnectsLate(t *testing.T) {
	t.Parallel()
	dsn, err := url.Parse(pgtest.New(t).Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	upstream := dsn.Host
	// The proxy hangs up until the first failure is told.
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	reachable := make(chan struct{})
	go func() {
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			select {
			case <-reachable:
			default:
				_ = c.Close()
				continue
			}
			up, dialErr := (&net.Dialer{}).DialContext(t.Context(), "tcp", upstream)
			if dialErr != nil {
				_ = c.Close()
				continue
			}
			go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
			go func() { _, _ = io.Copy(c, up); _ = c.Close() }()
		}
	}()
	dsn.Host = ln.Addr().String()
	failures := 0
	pool, err := postgres.WaitForPool(t.Context(), dsn.String(), 30*time.Second, func(error) {
		failures++
		if failures == 1 {
			close(reachable)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	if failures == 0 {
		t.Fatal("no failed try was told")
	}
}

// Waiting helps neither a bad URL nor a refused login, and an unreachable
// database fails once patience is over.
func TestWaitForPoolFails(t *testing.T) {
	t.Parallel()
	refused, err := url.Parse(pgtest.New(t).Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	refused.Path = "/no_such_database"
	for name, tc := range map[string]struct {
		url      string
		patience time.Duration
		tries    int
	}{
		"bad url":     {"postgres://%zz", time.Minute, 0},
		"refused":     {refused.String(), time.Minute, 0},
		"unreachable": {"postgres://none@127.0.0.1:1/none", 1500 * time.Millisecond, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tries := 0
			pool, err := postgres.WaitForPool(t.Context(), tc.url, tc.patience, func(error) { tries++ })
			if err == nil {
				pool.Close()
				t.Fatal("connected")
			}
			if tries != tc.tries {
				t.Fatalf("%d tries told, want %d: %v", tries, tc.tries, err)
			}
		})
	}
}
