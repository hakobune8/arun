-- Operator-owned PostgreSQL 17. Initialize once in a separate, empty target.
-- Only the trusted controller may read/update this row. Never grant DDL or
-- ledger access to workers, verifier jobs, browser clients or candidate code.
CREATE TABLE arun_control_v1 (
    singleton boolean PRIMARY KEY CHECK (singleton),
    holder text NOT NULL DEFAULT '',
    epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    deadline timestamptz NOT NULL DEFAULT '-infinity',
    body bytea NOT NULL DEFAULT ''::bytea
);
INSERT INTO arun_control_v1(singleton) VALUES (true);
