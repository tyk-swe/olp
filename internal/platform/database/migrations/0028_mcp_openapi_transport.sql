ALTER TABLE olp.mcp_servers
    DROP CONSTRAINT mcp_servers_transport_check,
    ADD CONSTRAINT mcp_servers_transport_check CHECK (
        transport = ANY (ARRAY['streamable_http'::text, 'sse'::text, 'stdio'::text, 'openapi'::text])
    );

ALTER TABLE olp.mcp_server_revisions
    ADD COLUMN openapi jsonb,
    ADD CONSTRAINT mcp_server_revisions_openapi_check CHECK (
        openapi IS NULL OR (jsonb_typeof(openapi) = 'object'::text AND octet_length(openapi::text) <= 2097152)
    );
