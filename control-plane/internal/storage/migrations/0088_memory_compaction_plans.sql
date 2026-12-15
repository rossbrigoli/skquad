-- 0088: S-461 memory maintenance ("Tidy up memory").
--
-- The squad owner (or a platform admin) asks an agent to tidy its long-term
-- memory. The control plane opens a plan and gives the agent a task; the
-- agent reads its memories in batches and submits a plan in batches through
-- its task-protocol memory_plan tool (authorized by plan -> task -> agent,
-- not a grantable built-in): memories to drop and groups to merge into one
-- shorter entry. Nothing changes until the user reviews the plan and
-- applies it; apply revalidates every op in one transaction.
--
-- memory_compaction_plans: one row per tidy-up. ops is the accumulated plan
-- (a JSON array of {id, kind: drop|merge, ids, content, reason}). Only one
-- open plan (planning or ready) per agent, enforced here rather than in the
-- handler so a double click or a retry cannot open two.
CREATE TABLE IF NOT EXISTS memory_compaction_plans (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id        uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    squad_id        uuid REFERENCES squads(id) ON DELETE CASCADE,
    task_id         uuid REFERENCES tasks(id) ON DELETE SET NULL,
    requested_by    uuid,
    status          TEXT NOT NULL DEFAULT 'planning'
                    CHECK (status IN ('planning', 'ready', 'applied', 'discarded', 'expired', 'failed')),
    ops             JSONB NOT NULL DEFAULT '[]'::jsonb,
    tokens_before   INTEGER NOT NULL DEFAULT 0,
    tokens_after    INTEGER NOT NULL DEFAULT 0,
    failure_reason  TEXT NOT NULL DEFAULT '',
    result          JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    applied_at      TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS memory_compaction_plans_one_open
    ON memory_compaction_plans (agent_id)
    WHERE status IN ('planning', 'ready');

CREATE INDEX IF NOT EXISTS memory_compaction_plans_agent_created
    ON memory_compaction_plans (agent_id, created_at DESC);

CREATE INDEX IF NOT EXISTS memory_compaction_plans_task
    ON memory_compaction_plans (task_id);

-- memory_compaction_batches: one row per submitted batch, so a replayed
-- batch (same seq, same payload) returns the stored plan and a different
-- payload under an existing seq is refused.
CREATE TABLE IF NOT EXISTS memory_compaction_batches (
    plan_id      uuid NOT NULL REFERENCES memory_compaction_plans(id) ON DELETE CASCADE,
    seq          INTEGER NOT NULL CHECK (seq >= 0),
    payload_sha  TEXT NOT NULL,
    final        BOOLEAN NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (plan_id, seq)
);
