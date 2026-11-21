package testdb

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestNameIsUniqueAndFits(t *testing.T) {
	long := strings.Repeat("Very-Long Package.Name", 5)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		n := Name(long)
		if len(n) > maxName {
			t.Fatalf("%q is %d bytes", n, len(n))
		}
		if seen[n] {
			t.Fatalf("duplicate name %q", n)
		}
		seen[n] = true
		if !runName.MatchString(n) {
			t.Fatalf("%q does not match the sweep pattern", n)
		}
	}
	if n := Name("api"); !strings.HasPrefix(n, "agora_test_api_"+fmt.Sprint(os.Getpid())+"_") {
		t.Fatalf("Name(api) = %q", n)
	}
	if n := Name(""); !runName.MatchString(n) {
		t.Fatalf("Name(\"\") = %q", n)
	}
}

func TestStale(t *testing.T) {
	now := time.Now()
	me := os.Getpid()
	name := func(pid int, at time.Time) string {
		return fmt.Sprintf("agora_test_api_%d_%d_abc123", pid, at.Unix())
	}
	dead := 1 << 30 // no such pid
	for _, c := range []struct {
		name  string
		local bool
		want  bool
	}{
		{name(me, now), true, false},                  // a live run
		{name(me, now.Add(-2*time.Hour)), true, true}, // too old
		{name(dead, now), true, true},                 // its run is gone
		{name(dead, now), false, false},               // remote: pids mean nothing here
		{name(dead, now.Add(-2*time.Hour)), false, true},
		{"agora_test", true, false},
		{"agora_test_api", true, false},
		{"agora_test_db_migrate", true, false},
		{"agora_test_api_james0024", true, false},
		{"someone_else_1_1_abc123", true, false},
	} {
		if got := Stale(c.name, c.local, now); got != c.want {
			t.Errorf("Stale(%q, local=%v) = %v, want %v", c.name, c.local, got, c.want)
		}
	}
}

// TestCreateSweepsAndDrops makes a database for a dead run, one for a dead
// run that someone is still connected to, and one for a live (this) run,
// then checks that Create sweeps only the first, and that Drop removes the
// database it made.
func TestCreateSweepsAndDrops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, AdminURL())
	if err != nil {
		t.Skipf("Postgres unavailable at %s (%v); set AGORA_TEST_DATABASE_URL", AdminURL(), err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) }) // after the drops below, which use it
	exists := func(name string) bool {
		var ok bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !isLocal(mustURL(t, AdminURL())) {
		t.Skip("sweep by pid only applies to a local Postgres")
	}
	gone := fmt.Sprintf("agora_test_sweep_%d_%d_%s", 1<<30, time.Now().Unix(), "dead00")
	busy := fmt.Sprintf("agora_test_sweep_%d_%d_%s", 1<<30, time.Now().Unix(), "dead01")
	kept := Name("sweep_kept")
	for _, n := range []string{gone, busy, kept} {
		if _, err := conn.Exec(ctx, `CREATE DATABASE `+n); err != nil {
			t.Fatal(err)
		}
	}
	bu := mustURL(t, AdminURL())
	bu.Path = "/" + busy
	bconn, err := pgx.Connect(ctx, bu.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bconn.Close(context.Background())
		_, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+kept+` WITH (FORCE)`)
		_, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+gone+` WITH (FORCE)`)
		_, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+busy+` WITH (FORCE)`)
	})

	d, err := Create(ctx, "sweep")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	if exists(gone) {
		t.Errorf("Create left %s, whose run is gone", gone)
	}
	if !exists(busy) {
		t.Errorf("Create swept %s, which has a live connection", busy)
	}
	bconn.Close(ctx)
	if !exists(kept) {
		t.Errorf("Create swept %s, whose run is live", kept)
	}
	if !exists(d.Name) {
		t.Fatalf("Create did not make %s", d.Name)
	}
	if err := d.Drop(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(d.Name) {
		t.Errorf("Drop left %s", d.Name)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
