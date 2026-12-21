-- One entry per consecutive key-only authority generation. Other changes
-- reset the suffix, forcing the next reader through the full snapshot.
ALTER TABLE olp.runtime_authority
    ADD COLUMN changed_keys text[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT changed_keys_bounded CHECK (cardinality(changed_keys) <= 128);

-- Retain only the provider and route entries needed for video job pins.
-- Native JSON preserves the same representation as the immutable release.
CREATE TABLE olp.runtime_media_entries (
    release_id uuid NOT NULL REFERENCES olp.runtime_releases(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('provider', 'route')),
    entry_id text NOT NULL,
    document json NOT NULL,
    PRIMARY KEY (release_id, kind, entry_id)
);
