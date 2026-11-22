package db

import (
	"context"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/testdb"
)

// TestMemberHandlesMigration: 0048 marks every existing member onboarded and
// leaves their handle and name alone (issue 0046).
func TestMemberHandlesMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	d, err := testdb.Create(ctx, "db_migrate")
	if err != nil {
		t.Skipf("Postgres unavailable at %s (%v); set AGORA_TEST_DATABASE_URL", testdb.AdminURL(), err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	pool, err := Open(ctx, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate(ctx, pool, "0048"); err != nil {
		t.Fatal(err)
	}
	// Handles that predate the rules (a digit first, one character) stay.
	for _, m := range [][2]string{{"alex", "Alex Rivera"}, {"9lives", ""}, {"q", "Q"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO members (subject, handle, name) VALUES ($1, $2, $3)`, "s-"+m[0], m[0], m[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT handle, name, onboarded_at IS NOT NULL FROM members ORDER BY handle`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]string{"alex": "Alex Rivera", "9lives": "", "q": "Q"}
	n := 0
	for rows.Next() {
		var h, name string
		var onboarded bool
		if err := rows.Scan(&h, &name, &onboarded); err != nil {
			t.Fatal(err)
		}
		if w, ok := want[h]; !ok || w != name || !onboarded {
			t.Errorf("after 0048: %s %q onboarded=%v", h, name, onboarded)
		}
		n++
	}
	if n != 3 {
		t.Fatalf("%d members after the migration", n)
	}
	var cur string
	if err := pool.QueryRow(ctx, `SELECT agora_current_handle('alex')`).Scan(&cur); err != nil || cur != "alex" {
		t.Fatalf("agora_current_handle: %q %v", cur, err)
	}
}
