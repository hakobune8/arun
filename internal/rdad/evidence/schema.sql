-- Apply once to the operator-owned PostgreSQL 17 evidence database.
CREATE TABLE arun_evidence_v1 (
    id text PRIMARY KEY CHECK (length(id) = 64),
    manifest jsonb NOT NULL,
    retain_until timestamptz NOT NULL,
    source_bucket text NOT NULL DEFAULT '',
    source_version text NOT NULL DEFAULT '',
    current_bucket text NOT NULL DEFAULT '',
    current_version text NOT NULL DEFAULT '',
    removal text NOT NULL DEFAULT '' CHECK (removal IN ('','pending','removed')),
    CHECK ((source_version = '') = (current_version = '')),
    CHECK ((source_version = '') = (source_bucket = '')),
    CHECK ((current_version = '') = (current_bucket = ''))
);
