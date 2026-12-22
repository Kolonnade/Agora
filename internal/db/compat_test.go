package db

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kolonnade/Agora/internal/testdb"
)

func compatPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	d, err := testdb.Config.Create(ctx, "db_compat")
	if err != nil {
		t.Skipf("Postgres unavailable (%v); set AGORA_TEST_DATABASE_URL", err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	pool, err := Open(ctx, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

// TestMigratedDatabaseUnchanged: a database that earlier versions migrated
// has every file recorded by name in agora_migrations, and Migrate leaves it
// alone (0198). The table is made here as those versions made it.
func TestMigratedDatabaseUnchanged(t *testing.T) {
	ctx, pool := compatPool(t)
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS agora_migrations (
		name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	files, err := embedded.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, err := pool.Exec(ctx, `INSERT INTO agora_migrations VALUES ($1, '2026-01-02T03:04:05Z')`, f.Name()); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var rows, old, tables int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE applied_at = '2026-01-02T03:04:05Z'),
		(SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema'))
		FROM agora_migrations`).Scan(&rows, &old, &tables); err != nil {
		t.Fatal(err)
	}
	if rows != len(files) || old != len(files) || tables != 1 {
		t.Errorf("%d rows, %d of them untouched, want %d; %d tables, want only agora_migrations", rows, old, len(files), tables)
	}
}

// TestMigrateLockKey: Migrate waits for the advisory lock that every deployed
// version takes, so an old and a new server can start together (0198).
func TestMigrateLockKey(t *testing.T) {
	ctx, pool := compatPool(t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7461726)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Migrate(ctx, pool) }()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("Migrate did not wait for the lock: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND objid = 7461726 AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	var table *string
	if err := conn.QueryRow(ctx, `SELECT to_regclass('agora_migrations')::text`).Scan(&table); err != nil || table != nil {
		t.Errorf("Migrate made its table before it had the lock (%v)", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(7461726)`); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
