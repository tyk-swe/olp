-- Composite btree indexes on olp.mcp_tool_calls for project-scoped and server-scoped
-- filtered listing and windowed live analytics queries without full table scans.
CREATE INDEX mcp_tool_calls_project_started_at_id_idx
    ON olp.mcp_tool_calls USING btree (project_id, started_at DESC, id DESC);

CREATE INDEX mcp_tool_calls_server_started_at_id_idx
    ON olp.mcp_tool_calls USING btree (server_id, started_at DESC, id DESC);
