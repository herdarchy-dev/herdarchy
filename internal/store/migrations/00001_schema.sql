-- +goose Up
-- Schema 1: the store of one owning machine, as store init writes it. Every
-- table is STRICT and every enumerated column is constrained. Other tables
-- are added by the migrations of the commands that write them. Timestamps
-- are UTC RFC 3339 text.

CREATE TABLE store (
    singleton  INTEGER PRIMARY KEY CHECK (singleton = 1),
    store_id   TEXT    NOT NULL UNIQUE,
    machine_id TEXT    NOT NULL CHECK (machine_id <> ''),
    created_at TEXT    NOT NULL
) STRICT;

CREATE TABLE targets (
    name     TEXT    NOT NULL CHECK (name <> ''),
    revision INTEGER NOT NULL CHECK (revision >= 1),
    PRIMARY KEY (name, revision)
) STRICT;

-- The local enrollment: this store, its machine and the target revision.
CREATE TABLE enrollment (
    singleton       INTEGER PRIMARY KEY CHECK (singleton = 1),
    store_id        TEXT    NOT NULL REFERENCES store (store_id),
    target          TEXT    NOT NULL,
    target_revision INTEGER NOT NULL,
    enrolled_at     TEXT    NOT NULL,
    FOREIGN KEY (target, target_revision) REFERENCES targets (name, revision)
) STRICT;

-- Expected peer routes: the pinned source store and machine of each.
CREATE TABLE peer_routes (
    route_id          TEXT    PRIMARY KEY CHECK (route_id <> ''),
    source_store_id   TEXT    NOT NULL,
    source_machine_id TEXT    NOT NULL CHECK (source_machine_id <> ''),
    enabled_revision  INTEGER NOT NULL CHECK (enabled_revision >= 1)
) STRICT;

CREATE TABLE peer_route_kinds (
    route_id TEXT NOT NULL REFERENCES peer_routes (route_id),
    kind     TEXT NOT NULL CHECK (kind IN ('inventory', 'reports', 'observations')),
    PRIMARY KEY (route_id, kind)
) STRICT;
