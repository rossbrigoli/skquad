-- S-328 design change (Ross, 2026-12-02): GitHub is fully decoupled from
-- skquad; the inbound CI-result hook (0072) is reverted. Drop the table the
-- reverted migration created. Forward-drop instead of editing 0072 because
-- deployed databases already applied it.

DROP TABLE IF EXISTS task_ci_links;
