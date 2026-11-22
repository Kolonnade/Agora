-- Pipeline metrics for one team (0018): velocity, time in each status,
-- stalls, quality and cost, from Agora's own tables. Read-only.
--
--   psql "$DATABASE_URL" -v team=core -f scripts/pipeline-metrics.sql
--
-- Time in status comes from the task.updated events (the event log keeps
-- every change of a task with its status); runs and jobs from agent_runs
-- and task_jobs. Token use is not stored by Agora: take it from the CLIs'
-- own logs (see docs/experiments/0018-first-run.md).

\set ON_ERROR_STOP on
\pset footer off

\echo '== Tasks: elapsed, rounds, builds, runs'
WITH t AS (
  SELECT k.* FROM tasks k JOIN teams tm ON tm.id = k.team_id WHERE tm.slug = :'team'
), done AS (
  SELECT (e.data->>'id')::uuid AS task_id, min(e.created_at) AS at FROM events e
  WHERE e.type = 'task.updated' AND e.data->>'status' = 'done' GROUP BY 1
)
SELECT left(t.id::text, 8) AS task, t.issue, left(t.title, 40) AS title, t.status,
       to_char(COALESCE(d.at, now()) - t.created_at, 'HH24:MI:SS') AS elapsed,
       t.review_rounds AS rounds, t.build_failures AS failed_builds,
       (SELECT count(*) FROM task_jobs j WHERE j.task_id = t.id AND j.kind = 'build') AS builds,
       (SELECT count(*) FROM task_jobs j WHERE j.task_id = t.id AND j.kind = 'merge') AS merges,
       (SELECT count(*) FROM agent_runs x WHERE x.task_id = t.id) AS runs,
       (SELECT count(*) FROM agent_runs x WHERE x.task_id = t.id AND x.status = 'failed') AS failed_runs,
       t.merge_commit
FROM t LEFT JOIN done d ON d.task_id = t.id
ORDER BY t.created_at;

\echo '== Time in each status (minutes, summed over the team''s tasks)'
WITH t AS (
  SELECT k.id, k.created_at FROM tasks k JOIN teams tm ON tm.id = k.team_id WHERE tm.slug = :'team'
), changes AS (
  SELECT t.id AS task_id, t.created_at AS at, 'open' AS status FROM t
  UNION ALL
  SELECT (e.data->>'id')::uuid, e.created_at, e.data->>'status' FROM events e JOIN t ON t.id = (e.data->>'id')::uuid
  WHERE e.type IN ('task.updated', 'task.created')
), spans AS (
  SELECT task_id, status, at, lead(at, 1, now()) OVER (PARTITION BY task_id ORDER BY at) AS until FROM changes
)
SELECT status, round(sum(extract(epoch FROM until - at)) / 60, 1) AS minutes, count(DISTINCT task_id) AS tasks
FROM spans WHERE status NOT IN ('done', 'cancelled') GROUP BY status ORDER BY minutes DESC;

\echo '== Runs per agent and duty (cost proxy: runs and run minutes)'
SELECT m.handle, COALESCE(NULLIF(tmm.duty, ''), CASE WHEN tm.pm_id = m.id THEN 'lead' ELSE '' END) AS duty, g.runtime, g.model,
       count(*) AS runs, count(*) FILTER (WHERE x.status = 'failed') AS failed,
       round(sum(extract(epoch FROM x.finished_at - x.started_at)) / 60, 1) AS run_minutes,
       round(avg(extract(epoch FROM x.started_at - x.created_at)), 1) AS avg_wait_s
FROM agent_runs x
JOIN members m ON m.id = x.agent_id JOIN agents g ON g.member_id = m.id
JOIN rooms r ON r.id = x.room_id JOIN teams tm ON tm.id = r.team_id AND tm.slug = :'team'
LEFT JOIN team_members tmm ON tmm.team_id = tm.id AND tmm.member_id = m.id
GROUP BY 1, 2, 3, 4 ORDER BY runs DESC;

\echo '== Jobs (build and merge) and their outcomes'
SELECT j.kind, j.status, count(*) AS jobs,
       round(avg(extract(epoch FROM j.finished_at - j.claimed_at)), 1) AS avg_s,
       round(avg(extract(epoch FROM j.claimed_at - j.created_at)), 1) AS avg_queue_s
FROM task_jobs j JOIN teams tm ON tm.id = j.team_id AND tm.slug = :'team'
GROUP BY 1, 2 ORDER BY 1, 2;

\echo '== Stalls: checks that woke the lead, and wakes held for a person'
SELECT m.via_label AS check, count(*) AS messages, count(*) FILTER (WHERE m.needs_human) AS held
FROM messages m JOIN rooms r ON r.id = m.room_id JOIN teams tm ON tm.id = r.team_id AND tm.slug = :'team'
WHERE m.via_key_id IS NULL AND m.via_label IN ('lull check', 'idle check', 'free check', 'pipeline')
GROUP BY 1 ORDER BY 1;

\echo '== Velocity'
WITH t AS (
  SELECT k.* FROM tasks k JOIN teams tm ON tm.id = k.team_id WHERE tm.slug = :'team'
)
SELECT count(*) FILTER (WHERE status = 'done') AS done, count(*) AS tasks,
       round((count(*) FILTER (WHERE status = 'done'))::numeric
             / NULLIF(extract(epoch FROM max(updated_at) - min(created_at)) / 3600, 0), 2) AS done_per_hour
FROM t;
