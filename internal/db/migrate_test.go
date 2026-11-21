package db

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestTeamsMigration applies the migrations before 0011_teams, fills in
// rooms with and without tasks, then applies 0011 and checks that each room
// with tasks got its own team (its members, its owner as owner), is linked
// to it, and that its tasks moved there.
func TestTeamsMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin := os.Getenv("AGORA_TEST_DATABASE_URL")
	if admin == "" {
		admin = "postgres:///agora_test?host=/tmp"
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Skipf("Postgres unavailable at %s (%v); set AGORA_TEST_DATABASE_URL", admin, err)
	}
	defer conn.Close(context.Background())
	const name = "agora_test_db_migrate"
	if _, err := conn.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`) })
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate(ctx, pool, "0011"); err != nil {
		t.Fatal(err)
	}

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	id := func(sql string, args ...any) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	alex := id(`INSERT INTO members (subject, handle, name) VALUES ('s-alex', 'alex', 'Alex') RETURNING id`)
	blake := id(`INSERT INTO members (subject, handle, name) VALUES ('s-blake', 'blake', 'Blake') RETURNING id`)
	room := func(slug, owner string, others ...string) string {
		r := id(`INSERT INTO rooms (slug, name, owner_id, bucket) VALUES ($1, $1, $2, $1) RETURNING id`, slug, owner)
		exec(`INSERT INTO room_members (room_id, member_id, role) VALUES ($1, $2, 'owner')`, r, owner)
		for _, o := range others {
			exec(`INSERT INTO room_members (room_id, member_id) VALUES ($1, $2)`, r, o)
		}
		return r
	}
	task := func(roomID, title string) string {
		var seq int64
		if err := pool.QueryRow(ctx, `UPDATE rooms SET last_seq = last_seq + 1 WHERE id = $1 RETURNING last_seq`, roomID).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		m := id(`INSERT INTO messages (room_id, seq, author_id, body) VALUES ($1, $2, $3, $4) RETURNING id`, roomID, seq, alex, "**Task:** "+title)
		return id(`INSERT INTO tasks (room_id, message_id, title, created_by) VALUES ($1, $2, $3, $4) RETURNING id`, roomID, m, title, alex)
	}
	general := room("general", alex, blake)
	ops := room("ops", blake)
	quiet := room("quiet", alex, blake)
	g1, g2 := task(general, "one"), task(general, "two")
	o1 := task(ops, "three")

	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	teamOf := func(roomID string) *string {
		var tid *string
		if err := pool.QueryRow(ctx, `SELECT team_id::text FROM rooms WHERE id = $1`, roomID).Scan(&tid); err != nil {
			t.Fatal(err)
		}
		return tid
	}
	gt, ot := teamOf(general), teamOf(ops)
	if gt == nil || ot == nil || *gt == *ot {
		t.Fatalf("rooms with tasks not linked to their own teams: %v %v", gt, ot)
	}
	if qt := teamOf(quiet); qt != nil {
		t.Fatalf("a room without tasks got a team: %v", *qt)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM teams`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("teams: %d %v", n, err)
	}
	var slug, tname, owner string
	if err := pool.QueryRow(ctx, `SELECT slug, name, owner_id::text FROM teams WHERE id = $1`, *gt).Scan(&slug, &tname, &owner); err != nil {
		t.Fatal(err)
	}
	if slug != "general" || tname != "general" || owner != alex {
		t.Fatalf("general's team: %s %s %s", slug, tname, owner)
	}
	members := map[string]string{}
	rows, err := pool.Query(ctx, `SELECT member_id::text, role FROM team_members WHERE team_id = $1`, *gt)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var m, role string
		if err := rows.Scan(&m, &role); err != nil {
			t.Fatal(err)
		}
		members[m] = role
	}
	if len(members) != 2 || members[alex] != "owner" || members[blake] != "member" {
		t.Fatalf("general's team members %v", members)
	}
	for task, want := range map[string]string{g1: *gt, g2: *gt, o1: *ot} {
		var got string
		if err := pool.QueryRow(ctx, `SELECT team_id::text FROM tasks WHERE id = $1`, task).Scan(&got); err != nil || got != want {
			t.Fatalf("task %s team %s, want %s (%v)", task, got, want, err)
		}
	}
	// New tasks must name a team.
	m := id(`INSERT INTO messages (room_id, seq, author_id, body) VALUES ($1, 99, $2, 'x') RETURNING id`, quiet, alex)
	if _, err := pool.Exec(ctx, `INSERT INTO tasks (room_id, message_id, title, created_by) VALUES ($1, $2, 'x', $3)`, quiet, m, alex); err == nil {
		t.Fatal("a task without a team was accepted")
	}
}
