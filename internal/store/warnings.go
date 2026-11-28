package store

import (
	"context"
	"time"

	"github.com/Kolonnade/Agora/internal/agentrisk"
)

// Full-access warnings (0107): a person's dismissals, by agent and kind.

// DismissAgentWarning hides one warning on one agent for a person until
// until, at the warning's current level.
func (s *Store) DismissAgentWarning(ctx context.Context, memberID, agentID, kind string, level int, until time.Time) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO agent_warning_dismissals (member_id, agent_id, warning, level, until) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (member_id, agent_id, warning) DO UPDATE SET level = EXCLUDED.level, until = EXCLUDED.until, created_at = now()`,
		memberID, agentID, kind, level, until)
	return err
}

// AgentWarningDismissals returns a person's unexpired dismissals, keyed by
// agent id and then warning kind.
func (s *Store) AgentWarningDismissals(ctx context.Context, memberID string) (map[string]map[string]agentrisk.Dismissal, error) {
	out := map[string]map[string]agentrisk.Dismissal{}
	rows, err := s.Pool.Query(ctx, `SELECT agent_id::text, warning, level, until FROM agent_warning_dismissals
		WHERE member_id = $1 AND until > now()`, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var agent, kind string
		var d agentrisk.Dismissal
		if err := rows.Scan(&agent, &kind, &d.Level, &d.Until); err != nil {
			return nil, err
		}
		if out[agent] == nil {
			out[agent] = map[string]agentrisk.Dismissal{}
		}
		out[agent][kind] = d
	}
	return out, rows.Err()
}
