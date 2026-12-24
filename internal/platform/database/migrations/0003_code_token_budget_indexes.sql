-- Support indexed per-project window scans during code-mode token budget
-- reservation without touching historical attempts from prior windows.
CREATE INDEX code_attempts_project_created
    ON olp.code_attempts (project_id, created_at)
    INCLUDE (route_id, api_key_id, state, reserved_tokens, reported_tokens, id);

-- Narrow enabled token budget lookups by project during admission.
CREATE INDEX code_token_budgets_project_enabled
    ON olp.code_token_budgets (project_id)
    WHERE enabled;
