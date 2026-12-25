INSERT INTO olp.settings (key, value, etag, updated_by)
SELECT defaults.key, defaults.value, gen_random_uuid(), actor.updated_by
FROM (
  VALUES
    ('health.failure_threshold', '5'),
    ('health.failure_window_seconds', '30'),
    ('health.circuit_open_seconds', '30'),
    ('health.rate_limit_cooldown_seconds', '10'),
    ('health.max_cooldown_seconds', '60'),
    ('health.credential_cooldown_seconds', '60')
) AS defaults(key, value)
CROSS JOIN (
  SELECT updated_by
  FROM olp.settings
  ORDER BY updated_at ASC
  LIMIT 1
) AS actor
ON CONFLICT (key) DO NOTHING;
