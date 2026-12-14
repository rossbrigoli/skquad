-- 0087: wake-path segment columns (S-454, additive-only per the S-452 ruling).
-- The claim-based SLO fields (queue_ms, scaleup_ms, claim_delay_ms, e2e_ms)
-- stay exactly as they are; re-baselining the 20 s SLO is Ross's call once
-- segment data exists. These nullable columns let the confounded warm rows
-- be filtered instead: a warm container's claim_delay_ms is wall-clock since
-- the CR write and includes the runtime draining its inbox before claiming
-- (each consult-mail is a full LLM turn). The runtime now reports, per wake
-- window: boot_ms (interpreter import -> wake loop start), inbox_ms (wall
-- time spent in inbox runs with messages before the first claim) and
-- inbox_runs (how many such runs). pre_claim_ms is derived control-plane
-- side: claim_delay_ms minus inbox_ms, i.e. the wake latency with the inbox
-- drain taken out. segments_reported marks rows whose runtime sent segment
-- data, so samples from old runtimes can be excluded from segment analysis.
ALTER TABLE wake_latency ADD COLUMN IF NOT EXISTS boot_ms double precision;
ALTER TABLE wake_latency ADD COLUMN IF NOT EXISTS inbox_ms double precision;
ALTER TABLE wake_latency ADD COLUMN IF NOT EXISTS pre_claim_ms double precision;
ALTER TABLE wake_latency ADD COLUMN IF NOT EXISTS inbox_runs integer;
ALTER TABLE wake_latency ADD COLUMN IF NOT EXISTS segments_reported boolean NOT NULL DEFAULT false;
