package platform

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
)

func Env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func OpenDB(ctx context.Context, url, migrations string) (*pgxpool.Pool, error) {
	m, err := migrate.New("file://"+migrations, url)
	if err != nil {
		return nil, fmt.Errorf("open migrations: %w", err)
	}
	err = m.Up()
	sourceErr, databaseErr := m.Close()
	if err != nil && err != migrate.ErrNoChange {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if sourceErr != nil {
		return nil, sourceErr
	}
	if databaseErr != nil {
		return nil, databaseErr
	}
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	config.MaxConns = 10
	config.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
