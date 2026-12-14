-- 0084: partial index for the dev-auth agent-credential lookup (S-394).
--
-- In dev auth mode the control plane refuses to upgrade a request that
-- presents an agent bearer to the dev admin (S-361). It checks the bearer's
-- hash with AgentCredentialHashExists, which ran as a sequential scan of
-- agent_identities. Identities without a credential keep '' and never
-- match, so the index leaves them out. The query repeats the predicate
-- (credential_hash <> '') so a generic plan can use the index too.
-- agent_identities holds one row per agent, so a plain (non-concurrent)
-- build is short.
CREATE INDEX IF NOT EXISTS agent_identities_credential_hash_idx
    ON agent_identities (credential_hash)
    WHERE credential_hash <> '';
