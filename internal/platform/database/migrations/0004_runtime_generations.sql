CREATE TABLE olp.runtime_authority (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    id uuid NOT NULL,
    sequence bigint NOT NULL DEFAULT 0
);

CREATE TABLE olp.runtime_publication (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    sequence bigint NOT NULL DEFAULT 0
);

INSERT INTO olp.runtime_authority(id, sequence)
SELECT authority_id, authority_sequence FROM olp.installation;

INSERT INTO olp.runtime_publication(sequence)
SELECT greatest(release_sequence, (SELECT max(sequence) FROM olp.runtime_releases))
FROM olp.installation;

ALTER TABLE olp.installation
    DROP COLUMN authority_id,
    DROP COLUMN authority_sequence,
    DROP COLUMN release_sequence;
