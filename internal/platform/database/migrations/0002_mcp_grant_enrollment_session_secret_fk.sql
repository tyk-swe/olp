ALTER TABLE ONLY olp.mcp_grant_enrollments
    DROP CONSTRAINT mcp_grant_enrollments_session_secret_id_fkey,
    ADD CONSTRAINT mcp_grant_enrollments_session_secret_id_fkey FOREIGN KEY (session_secret_id) REFERENCES olp.secrets(id) ON DELETE SET NULL;
