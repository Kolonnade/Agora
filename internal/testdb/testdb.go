// Package testdb makes a private Postgres database for one test run and
// drops it afterwards, so test runs that overlap on one machine (two
// checkouts, two agents, an agent and a person) never touch each other's
// data.
//
// Each run's database is named agora_test_<label>_<pid>_<unix>_<random>.
// Before creating one, Create sweeps up databases left by runs that crashed:
// those with no open connections whose run is over an hour old, or whose pid
// is no longer running (when Postgres is on this machine). A live run keeps
// a connection open to its database for as long as it lives, and the sweep
// drops without FORCE, so it can never drop a database a live run is using.
//
// Postgres defaults to postgres:///agora_test?host=/tmp; override with
// AGORA_TEST_DATABASE_URL (URL form).
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// Prefix starts every test database name.
const Prefix = "agora_test_"

// StaleAfter is how old a run's database must be before the sweep drops it
// regardless of its pid.
const StaleAfter = time.Hour

// maxName is Postgres's identifier limit (NAMEDATALEN - 1).
const maxName = 63

// lockKey serializes create and sweep across test binaries.
const lockKey = 7461727

// AdminURL is the database used to create and drop test databases.
func AdminURL() string {
	if u := os.Getenv("AGORA_TEST_DATABASE_URL"); u != "" {
		return u
	}
	return "postgres:///agora_test?host=/tmp"
}

// DB is one run's database.
type DB struct {
	Name string
	URL  string

	admin string
	keep  *pgx.Conn // held open so the sweep in other runs leaves this one alone
}

var (
	nonIdent = regexp.MustCompile(`[^a-z0-9_]+`)
	// runName matches names made by Create: <prefix><label>_<pid>_<unix>_<hex>.
	runName = regexp.MustCompile(`^` + Prefix + `(?:[a-z0-9_]*_)?([0-9]+)_([0-9]+)_[0-9a-f]{6}$`)
)

// Name builds a unique database name for a run labelled label.
func Name(label string) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	suffix := fmt.Sprintf("_%d_%d_%s", os.Getpid(), time.Now().Unix(), hex.EncodeToString(b[:]))
	label = strings.Trim(nonIdent.ReplaceAllString(strings.ToLower(label), "_"), "_")
	if room := maxName - len(Prefix) - len(suffix); len(label) > room {
		label = strings.TrimRight(label[:room], "_")
	}
	if label == "" {
		return Prefix + suffix[1:]
	}
	return Prefix + label + suffix
}

// Create sweeps up stale test databases, then creates a fresh, empty one for
// this run. Call Drop when the run ends.
func Create(ctx context.Context, label string) (*DB, error) {
	admin := AdminURL()
	u, err := url.Parse(admin)
	if err != nil {
		return nil, fmt.Errorf("AGORA_TEST_DATABASE_URL must be a URL: %w", err)
	}
	cctx, ccancel := context.WithTimeout(ctx, 3*time.Second)
	conn, err := pgx.Connect(cctx, admin)
	ccancel()
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		return nil, err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey)

	sweep(ctx, conn, isLocal(u))

	name := Name(label)
	if _, err := conn.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{name}.Sanitize()); err != nil {
		return nil, err
	}
	u.Path = "/" + name
	d := &DB{Name: name, URL: u.String(), admin: admin}
	if d.keep, err = pgx.Connect(ctx, d.URL); err != nil {
		_, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize()+` WITH (FORCE)`)
		return nil, err
	}
	return d, nil
}

// Drop closes this run's connections to its database and drops it.
func (d *DB) Drop(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if d.keep != nil {
		d.keep.Close(ctx)
		d.keep = nil
	}
	conn, err := pgx.Connect(ctx, d.admin)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{d.Name}.Sanitize()+` WITH (FORCE)`)
	return err
}

// sweep drops databases left by runs that ended without dropping them.
// Errors are ignored: a database it cannot drop is someone else's to keep.
func sweep(ctx context.Context, conn *pgx.Conn, local bool) {
	rows, err := conn.Query(ctx, `SELECT d.datname FROM pg_database d
		WHERE d.datname LIKE 'agora\_test\_%'
		AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.datname = d.datname)`)
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, name := range names {
		if !Stale(name, local, time.Now()) {
			continue
		}
		// No FORCE: if a run has connected since the query above, this fails.
		_, _ = conn.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize())
	}
}

// Stale reports whether name was made by Create for a run that is over:
// older than StaleAfter, or (when Postgres is local) whose pid is gone.
// Names Create did not make are never stale.
func Stale(name string, local bool, now time.Time) bool {
	m := runName.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	pid, err1 := strconv.Atoi(m[1])
	unix, err2 := strconv.ParseInt(m[2], 10, 64)
	if err1 != nil || err2 != nil {
		return false
	}
	if now.Sub(time.Unix(unix, 0)) > StaleAfter {
		return true
	}
	return local && pid != os.Getpid() && !alive(pid)
}

func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// isLocal reports whether the database server is on this machine, so a pid
// in a database name can be checked.
func isLocal(u *url.URL) bool {
	host := u.Hostname()
	if h := u.Query().Get("host"); h != "" {
		host = h
	}
	switch {
	case host == "", strings.HasPrefix(host, "/"), host == "localhost", host == "127.0.0.1", host == "::1":
		return true
	}
	return false
}
