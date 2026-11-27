package db

import (
	"context"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/testdb"
)

// TestRoomCreatorMigration: 0071 gives an agent-owned room to the agent's
// owner, who joins it as owner on their Ground floor; the agent stays as a
// member and is recorded as its creator (0121). A person's room is untouched.
func TestRoomCreatorMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	d, err := testdb.Create(ctx, "db_migrate_0071")
	if err != nil {
		t.Skipf("Postgres unavailable at %s (%v); set AGORA_TEST_DATABASE_URL", testdb.AdminURL(), err)
	}
	t.Cleanup(func() { _ = d.Drop(context.Background()) })
	pool, err := Open(ctx, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrate(ctx, pool, "0071"); err != nil {
		t.Fatal(err)
	}
	var person, agent, other string
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(pool.QueryRow(ctx, `INSERT INTO members (subject, handle, name) VALUES ('s-p', 'pat', 'Pat') RETURNING id`).Scan(&person))
	must(pool.QueryRow(ctx, `INSERT INTO members (subject, handle, name) VALUES ('s-o', 'olga', 'Olga') RETURNING id`).Scan(&other))
	must(pool.QueryRow(ctx, `INSERT INTO members (handle, name, kind, owner_id) VALUES ('bot', 'Bot', 'agent', $1) RETURNING id`, person).Scan(&agent))
	var den, mine string
	must(pool.QueryRow(ctx, `INSERT INTO rooms (slug, name, owner_id, bucket) VALUES ('den', 'Den', $1, 'b-den') RETURNING id`, agent).Scan(&den))
	must(pool.QueryRow(ctx, `INSERT INTO rooms (slug, name, owner_id, bucket) VALUES ('mine', 'Mine', $1, 'b-mine') RETURNING id`, other).Scan(&mine))
	var fa, fo string
	must(pool.QueryRow(ctx, `INSERT INTO room_floors (member_id, name, ground, position) VALUES ($1, 'Ground floor', true, 0) RETURNING id`, agent).Scan(&fa))
	must(pool.QueryRow(ctx, `INSERT INTO room_floors (member_id, name, ground, position) VALUES ($1, 'Ground floor', true, 0) RETURNING id`, other).Scan(&fo))
	_, err = pool.Exec(ctx, `INSERT INTO room_members (room_id, member_id, role, floor_id) VALUES ($1, $2, 'owner', $3), ($4, $5, 'owner', $6)`, den, agent, fa, mine, other, fo)
	must(err)

	must(Migrate(ctx, pool))

	var owner, createdBy string
	must(pool.QueryRow(ctx, `SELECT owner_id, COALESCE(created_by::text, '') FROM rooms WHERE id = $1`, den).Scan(&owner, &createdBy))
	if owner != person || createdBy != agent {
		t.Errorf("den: owner %s created_by %s", owner, createdBy)
	}
	roles := map[string]string{}
	rows, err := pool.Query(ctx, `SELECT member_id, role, floor_id IS NOT NULL FROM room_members WHERE room_id = $1`, den)
	must(err)
	for rows.Next() {
		var id, role string
		var floor bool
		must(rows.Scan(&id, &role, &floor))
		roles[id] = role
		if !floor {
			t.Errorf("the owner joined without a floor")
		}
	}
	if roles[person] != "owner" || roles[agent] != "member" {
		t.Errorf("den roles %v", roles)
	}
	must(pool.QueryRow(ctx, `SELECT owner_id, COALESCE(created_by::text, '') FROM rooms WHERE id = $1`, mine).Scan(&owner, &createdBy))
	if owner != other || createdBy != "" {
		t.Errorf("mine: owner %s created_by %q", owner, createdBy)
	}
}
