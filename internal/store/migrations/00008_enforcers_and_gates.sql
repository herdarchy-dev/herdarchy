-- +goose Up
-- Schema 8: patrol-to-meta episode notices, hook/enforcer liveness ledger,
-- verifiable evidence records, decision/approval registry, and capture candidates.

CREATE TABLE patrol_notices (
    episode_key TEXT NOT NULL PRIMARY KEY CHECK (episode_key <> ''),
    machine     TEXT NOT NULL CHECK (machine <> ''),
    kind        TEXT NOT NULL CHECK (kind <> ''),
    subject     TEXT NOT NULL CHECK (subject <> ''),
    message_id  TEXT NOT NULL REFERENCES messages (message_id),
    notified_at TEXT NOT NULL,
    resolved_at TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX patrol_notices_open ON patrol_notices (episode_key) WHERE resolved_at = '';

CREATE TABLE enforcer_events (
    event_id   TEXT NOT NULL PRIMARY KEY CHECK (event_id <> ''),
    enforcer   TEXT NOT NULL CHECK (enforcer <> ''),
    host       TEXT NOT NULL DEFAULT '',
    role       TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '',
    decision   TEXT NOT NULL CHECK (decision IN ('ok', 'allow', 'block', 'refuse', 'error')),
    detail     TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
) STRICT;

CREATE INDEX enforcer_events_role_time ON enforcer_events (role, created_at);
CREATE INDEX enforcer_events_time ON enforcer_events (created_at);

CREATE TABLE evidence (
    evidence_id   TEXT NOT NULL PRIMARY KEY CHECK (evidence_id <> ''),
    task_id       TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL CHECK (role <> ''),
    kind          TEXT NOT NULL CHECK (kind IN ('pr', 'run', 'deploy', 'render', 'waiver')),
    target        TEXT NOT NULL DEFAULT '',
    head_sha      TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL CHECK (status IN ('pass', 'fail', 'waived')),
    summary       TEXT NOT NULL DEFAULT '',
    output_hash   TEXT NOT NULL DEFAULT '',
    artifact_path TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL
) STRICT;

CREATE INDEX evidence_task_head ON evidence (task_id, head_sha, created_at);
CREATE INDEX evidence_role_time ON evidence (role, created_at);

CREATE TABLE decisions (
    decision_key     TEXT NOT NULL PRIMARY KEY CHECK (decision_key <> ''),
    kind             TEXT NOT NULL CHECK (kind IN ('question', 'approval', 'ruling')),
    repo_ref         TEXT NOT NULL DEFAULT '',
    operation        TEXT NOT NULL DEFAULT '',
    head_sha         TEXT NOT NULL DEFAULT '',
    prompt           TEXT NOT NULL DEFAULT '',
    answer           TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL CHECK (status IN ('open', 'answered', 'superseded')),
    supersede_reason TEXT NOT NULL DEFAULT '',
    message_id       TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL,
    updated_at       TEXT NOT NULL
) STRICT;

CREATE INDEX decisions_repo_op ON decisions (repo_ref, operation, status);

CREATE TABLE capture_candidates (
    candidate_id       TEXT NOT NULL PRIMARY KEY CHECK (candidate_id <> ''),
    role               TEXT NOT NULL CHECK (role <> ''),
    source_span        TEXT NOT NULL DEFAULT '',
    summary            TEXT NOT NULL CHECK (summary <> ''),
    status             TEXT NOT NULL CHECK (status IN ('open', 'linked', 'dismissed')),
    disposition_reason TEXT NOT NULL DEFAULT '',
    linked_id          TEXT NOT NULL DEFAULT '',
    created_at         TEXT NOT NULL,
    updated_at         TEXT NOT NULL
) STRICT;

CREATE INDEX capture_candidates_role_open ON capture_candidates (role, status) WHERE status = 'open';
CREATE UNIQUE INDEX capture_candidates_dedup ON capture_candidates (role, source_span) WHERE source_span <> '';
