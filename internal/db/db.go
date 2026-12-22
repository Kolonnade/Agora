// Package db opens Agora's PostgreSQL pool and applies its migrations.
package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kolonnade/Krepis/migrations"
)

//go:embed migrations/*.sql
var embedded embed.FS

// DefaultMaxConns is the pool size when the database URL sets none.
const DefaultMaxConns = 16

// Open connects to url and checks the connection.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	// pgx's default is max(4, CPUs): 4 connections on photon's 2 vCPU for
	// every request, the stream's LISTEN and the workers (0118). A
	// pool_max_conns in the URL still wins.
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = DefaultMaxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: %w", err)
	}
	return pool, nil
}

// Migrate applies every migration not yet recorded in agora_migrations, each in
// its own transaction, in file-name order. A lock keeps two replicas starting
// together from racing.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return migrate(ctx, pool, "")
}

// migrate applies migrations in order, stopping before the first whose
// name is before or later ("" applies them all).
func migrate(ctx context.Context, pool *pgxpool.Pool, before string) error {
	files, err := fs.Sub(embedded, "migrations")
	if err != nil {
		return err
	}
	// Never change the table or the lock key: every deployed version uses
	// them, and an old and a new server may start together (0198).
	return migrations.Apply(ctx, pool, files, "agora_migrations", &migrations.Options{LockKey: 7461726, Before: before})
}
