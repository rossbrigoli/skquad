-- S-328 (PARITY-P3): CI-to-agent feedback hook.
--
-- task_ci_links records which git branch a task's work lands on, so an
-- external CI callback (GitHub Actions posting PR results to
-- POST /api/v1/ci/results) can resolve branch -> task and comment on the
-- owning task without a human/parent agent in the loop.
--
-- The link is declared by the assignee itself through the agent-auth
-- endpoint PUT /api/v1/agents/me/tasks/{taskID}/ci-link (the existing
-- workspace linkage cannot be reused: it requires a granted workspace
-- resource, which out-of-cluster agents building on Ross-style checkouts
-- do not have).
--
-- One link per task (task_id PK; re-linking replaces), one task per
-- (repo, branch) (unique index). Additive and idempotent: CREATE IF NOT
-- EXISTS only, no data rewrite, no triggers.

CREATE TABLE IF NOT EXISTS task_ci_links (
    task_id    uuid PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    repo       text NOT NULL,
    branch     text NOT NULL,
    agent_id   uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_task_ci_links_repo_branch
    ON task_ci_links (repo, branch);
