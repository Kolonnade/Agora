package db

import (
	"context"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/testdb"
)

// TestTeamsMigration applies the migrations before 0011_teams, fills in
// rooms with and without tasks, then applies 0011 and checks that each room
// with tasks got its own team (its members, its owner as owner), is linked
// to it, and that its tasks moved there.
func TestTeamsMigration(t *testing.T) {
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

// TestAgentProfilesMigration applies the migrations before 0041, adds agents
// with their runtime, model and effort, then applies 0041 and checks each
// got one profile, A, holding those settings, and that it is active (0037).
func TestAgentProfilesMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	d, err := testdb.Create(ctx, "db_profiles")
	if err != nil {
		t.Skipf("Postgres unavailable at %s (%v); set AGORA_TEST_DATABASE_URL", testdb.AdminURL(), err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	pool, err := Open(ctx, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate(ctx, pool, "0041"); err != nil {
		t.Fatal(err)
	}
	id := func(sql string, args ...any) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	owner := id(`INSERT INTO members (subject, handle, name) VALUES ('s-alex', 'alex', 'Alex') RETURNING id`)
	agents := map[string][3]string{
		"elliot": {"claude", "claude-opus-5-5", "high"},
		"quill":  {"codex", "", ""},
	}
	ids := map[string]string{}
	for h, s := range agents {
		ids[h] = id(`INSERT INTO members (kind, owner_id, handle, name) VALUES ('agent', $1, $2, $2) RETURNING id`, owner, h)
		if _, err := pool.Exec(ctx, `INSERT INTO agents (member_id, runtime, model, effort, scopes) VALUES ($1, $2, $3, $4, '{}')`, ids[h], s[0], s[1], s[2]); err != nil {
			t.Fatal(err)
		}
	}

	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for h, s := range agents {
		var name, runtime, model, effort string
		var n int
		var active bool
		if err := pool.QueryRow(ctx, `SELECT p.name, p.runtime, p.model, p.effort, g.active_profile_id = p.id,
			(SELECT count(*) FROM agent_profiles WHERE agent_id = $1)
			FROM agents g JOIN agent_profiles p ON p.agent_id = g.member_id WHERE g.member_id = $1`, ids[h]).
			Scan(&name, &runtime, &model, &effort, &active, &n); err != nil {
			t.Fatalf("%s: %v", h, err)
		}
		if n != 1 || name != "A" || !active || runtime != s[0] || model != s[1] || effort != s[2] {
			t.Errorf("%s: %d profiles, %s %s %q %q active=%v", h, n, name, runtime, model, effort, active)
		}
	}
	// Deleting an agent's member removes its profiles too.
	if _, err := pool.Exec(ctx, `DELETE FROM members WHERE id = $1`, ids["quill"]); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM agent_profiles WHERE agent_id = $1`, ids["quill"]).Scan(&left); err != nil || left != 0 {
		t.Fatalf("profiles left after delete: %d %v", left, err)
	}
}
