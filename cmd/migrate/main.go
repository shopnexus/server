// Command migrate applies pending migrations to DATABASE_URL.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/shopnexus/server/internal/platform/config"
	"github.com/shopnexus/server/internal/platform/postgres"
	"github.com/shopnexus/server/migrations"
)

// patience is how long the job waits for Postgres to answer.
const patience = 30 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if err := config.LoadDotEnv(".env"); err != nil {
		return fmt.Errorf("load .env: %w", err)
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	ctx := context.Background()
	pool, err := postgres.WaitForPool(ctx, url, patience, func(err error) {
		fmt.Fprintln(os.Stderr, "postgres does not answer yet:", err)
	})
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer pool.Close()

	applied, err := postgres.Migrate(ctx, pool, migrations.FS)
	for _, m := range applied {
		fmt.Println("applied", m.File())
	}
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if len(applied) == 0 {
		fmt.Println("no migrations to apply")
	}
	return nil
}
