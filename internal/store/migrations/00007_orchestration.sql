-- +goose Up
-- Schema 7: role hierarchy (D-1 Option A), cross-host SSH relay ledger,
-- and transactional handoff state machine (D-4 Option A).

CREATE TABLE roles (
    role          TEXT NOT NULL PRIMARY KEY CHECK (role <> '' AND role <> 'user' AND role <> 'patrol'),
    parent_role   TEXT REFERENCES roles (role),
    tier          TEXT NOT NULL CHECK (tier IN ('meta', 'lead', 'worker')),
    machine       TEXT NOT NULL DEFAULT 'local' CHECK (machine <> ''),
    pane_id       TEXT NOT NULL DEFAULT '',
    tab_id        TEXT NOT NULL DEFAULT '',
    workspace_id  TEXT NOT NULL DEFAULT '',
    worktree_path TEXT NOT NULL DEFAULT '',
    repo_root     TEXT NOT NULL DEFAULT '',
    agent_kind    TEXT NOT NULL DEFAULT '' CHECK (agent_kind IN ('', 'claude', 'codex', 'agy')),
    state         TEXT NOT NULL CHECK (state IN ('active', 'collected', 'closed')),
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    CHECK (parent_role IS NULL OR parent_role <> role),
    CHECK ((role = 'meta') = (tier = 'meta')),
    CHECK (tier <> 'meta' OR parent_role IS NULL)
) STRICT;

CREATE INDEX roles_parent_active ON roles (parent_role) WHERE state = 'active';

CREATE TABLE remote_relays (
    relay_id          TEXT NOT NULL PRIMARY KEY CHECK (relay_id <> ''),
    direction         TEXT NOT NULL CHECK (direction IN ('outbound', 'inbound')),
    remote_machine    TEXT NOT NULL CHECK (remote_machine <> ''),
    remote_role       TEXT NOT NULL CHECK (remote_role <> ''),
    local_message_id  TEXT NOT NULL REFERENCES messages (message_id),
    remote_message_id TEXT NOT NULL DEFAULT '',
    state             TEXT NOT NULL CHECK (state IN ('pending', 'delivered', 'acked')),
    updated_at        TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX remote_relays_dedup
    ON remote_relays (direction, remote_machine, remote_message_id)
    WHERE remote_message_id <> '';

CREATE TABLE handoffs (
    handoff_id   TEXT NOT NULL PRIMARY KEY CHECK (handoff_id <> ''),
    role         TEXT NOT NULL CHECK (role <> '' AND role <> 'user' AND role <> 'patrol'),
    from_pane_id TEXT NOT NULL DEFAULT '',
    to_pane_id   TEXT NOT NULL DEFAULT '',
    target_kind  TEXT NOT NULL CHECK (target_kind IN ('claude', 'codex', 'agy')),
    bundle_path  TEXT NOT NULL DEFAULT '',
    state        TEXT NOT NULL CHECK (state IN ('preparing', 'staged', 'committed', 'aborted')),
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX handoffs_one_open_per_role
    ON handoffs (role)
    WHERE state IN ('preparing', 'staged');
