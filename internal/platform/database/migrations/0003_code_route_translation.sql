UPDATE olp.code_routes
SET draft = (draft - 'messages_to_codex' - 'chat_to_codex' - 'chat_to_antigravity')
    || CASE WHEN draft @> '{"messages_to_codex":true}' OR draft @> '{"chat_to_codex":true}' OR draft @> '{"chat_to_antigravity":true}'
            THEN '{"translation":true}'::jsonb ELSE '{}'::jsonb END
WHERE draft ?| ARRAY['messages_to_codex', 'chat_to_codex', 'chat_to_antigravity'];

UPDATE olp.code_route_revisions
SET document = (document - 'messages_to_codex' - 'chat_to_codex' - 'chat_to_antigravity')
    || CASE WHEN document @> '{"messages_to_codex":true}' OR document @> '{"chat_to_codex":true}' OR document @> '{"chat_to_antigravity":true}'
            THEN '{"translation":true}'::jsonb ELSE '{}'::jsonb END
WHERE document ?| ARRAY['messages_to_codex', 'chat_to_codex', 'chat_to_antigravity'];
