-- +goose Up
-- Schema 19: timed runtime policy overrides and append-only audit history.
CREATE TABLE policy_overrides (
 override_key TEXT PRIMARY KEY CHECK (override_key IN ('worker_kind','review_backend','max_concurrent:claude','max_concurrent:codex','max_concurrent:agy')),
 value TEXT NOT NULL CHECK (value <> '') CHECK ((override_key='worker_kind' AND value IN ('claude','codex','agy')) OR (override_key='review_backend' AND value IN ('agy','codex','claude')) OR (override_key LIKE 'max_concurrent:%' AND value NOT GLOB '*[^0-9]*')),
 expires_at TEXT NOT NULL CHECK (expires_at <> ''),
 reason TEXT NOT NULL DEFAULT '', set_by TEXT NOT NULL CHECK (set_by <> ''),
 created_at TEXT NOT NULL CHECK (created_at <> ''), updated_at TEXT NOT NULL CHECK (updated_at <> '')
) STRICT;
CREATE TABLE policy_override_events (
 event_id INTEGER PRIMARY KEY, override_key TEXT NOT NULL CHECK (override_key IN ('worker_kind','review_backend','max_concurrent:claude','max_concurrent:codex','max_concurrent:agy')),
 action TEXT NOT NULL CHECK (action IN ('set','clear','expired')), value TEXT NOT NULL DEFAULT '', expires_at TEXT, reason TEXT NOT NULL DEFAULT '',
 actor TEXT NOT NULL CHECK (actor <> ''), at TEXT NOT NULL CHECK (at <> '')
) STRICT;
-- +goose StatementBegin
CREATE TRIGGER policy_override_events_append_only_update BEFORE UPDATE ON policy_override_events
 BEGIN SELECT RAISE(ABORT,'policy_override_events is append-only'); END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER policy_override_events_append_only_delete BEFORE DELETE ON policy_override_events
 BEGIN SELECT RAISE(ABORT,'policy_override_events is append-only'); END;
-- +goose StatementEnd
