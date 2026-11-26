-- Waiting runner claims are woken, not polled (0118).
--
-- A runner's claim long-poll used to run ClaimRun against Postgres every
-- second while it waited. Now each change that can make work claimable
-- for an owner sends that owner's id on the agora_claims channel, and the
-- server wakes only that owner's waiting claims. A slow safety re-check
-- in the server still covers what no row change announces (an expired
-- lease, a job lease running out).
CREATE FUNCTION agora_claims_notify() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    owner uuid;
BEGIN
    IF TG_TABLE_NAME = 'agent_runs' THEN
        -- A run queued, or a run that ends (its agent's next queued run
        -- may start now).
        IF NEW.status = 'queued' OR (TG_OP = 'UPDATE' AND OLD.status = 'running' AND NEW.status <> 'running') THEN
            SELECT owner_id INTO owner FROM members WHERE id = NEW.agent_id;
        END IF;
    ELSIF TG_TABLE_NAME = 'task_jobs' THEN
        -- A job queued, or a running one that ends (a team's next merge
        -- may start).
        IF NEW.status = 'queued' OR (TG_OP = 'UPDATE' AND OLD.status = 'running' AND NEW.status <> 'running') THEN
            owner := NEW.owner_id;
        END IF;
    ELSIF TG_TABLE_NAME = 'room_git_requests' THEN
        owner := NEW.owner_id;
    END IF;
    IF owner IS NOT NULL THEN
        PERFORM pg_notify('agora_claims', owner::text);
    END IF;
    RETURN NULL;
END $$;

CREATE TRIGGER agent_runs_claims AFTER INSERT OR UPDATE OF status ON agent_runs
    FOR EACH ROW EXECUTE FUNCTION agora_claims_notify();
CREATE TRIGGER task_jobs_claims AFTER INSERT OR UPDATE OF status ON task_jobs
    FOR EACH ROW EXECUTE FUNCTION agora_claims_notify();
CREATE TRIGGER room_git_requests_claims AFTER INSERT ON room_git_requests
    FOR EACH ROW EXECUTE FUNCTION agora_claims_notify();

-- The heartbeat sends a hash of its runtimes report, and the full report
-- (model lists, about 100 KB) only when the hash changes (0118).
ALTER TABLE runners ADD COLUMN runtimes_hash text NOT NULL DEFAULT '';
