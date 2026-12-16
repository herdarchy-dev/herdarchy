-- +goose Up
-- Schema 1: the store of one owning machine. Every table is STRICT and every
-- enumerated state column is constrained. Workflow phases, attempts and
-- transitions are added by the migrations of the workflows that write them.
-- Timestamps are UTC RFC 3339 text.

-- Store, targets, enrollment and routes.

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

-- The last recorded coverage of a peer route. No row means missing.
CREATE TABLE peer_route_status (
    route_id   TEXT PRIMARY KEY REFERENCES peer_routes (route_id),
    status     TEXT NOT NULL CHECK (status IN ('available', 'missing', 'unusable', 'incompatible')),
    sampled_at TEXT NOT NULL
) STRICT;

CREATE TABLE import_positions (
    route_id TEXT    PRIMARY KEY REFERENCES peer_routes (route_id),
    position INTEGER NOT NULL CHECK (position >= 0)
) STRICT;

-- Evidence.

CREATE TABLE evidence (
    evidence_id TEXT PRIMARY KEY,
    scope       TEXT NOT NULL,
    locator     TEXT NOT NULL,
    digest      TEXT NOT NULL
) STRICT;

-- Roles, bindings and succession. A parent can be a role of another store,
-- so parent_id has no foreign key.

CREATE TABLE roles (
    role_id         TEXT    PRIMARY KEY,
    kind            TEXT    NOT NULL CHECK (kind IN ('meta', 'lead', 'worker')),
    parent_id       TEXT    CHECK (parent_id <> role_id),
    project_id      TEXT,
    machine_id      TEXT    NOT NULL CHECK (machine_id <> ''),
    target          TEXT,
    target_revision INTEGER,
    generation      INTEGER NOT NULL CHECK (generation >= 1),
    revision        INTEGER NOT NULL CHECK (revision >= 1),
    phase           TEXT    NOT NULL CHECK (phase IN ('starting', 'active', 'frozen', 'draining', 'stopped', 'transferred')),
    UNIQUE (role_id, kind),
    CHECK ((target IS NULL) = (target_revision IS NULL)),
    FOREIGN KEY (target, target_revision) REFERENCES targets (name, revision)
) STRICT;

CREATE TABLE role_evidence (
    role_id     TEXT NOT NULL REFERENCES roles (role_id),
    evidence_id TEXT NOT NULL REFERENCES evidence (evidence_id),
    PRIMARY KEY (role_id, evidence_id)
) STRICT;

-- A binding is verified when it has a persisted proof.
CREATE TABLE bindings (
    binding_id         TEXT    PRIMARY KEY,
    role_id            TEXT    NOT NULL REFERENCES roles (role_id),
    epoch              INTEGER NOT NULL CHECK (epoch >= 1),
    current            INTEGER NOT NULL CHECK (current IN (0, 1)),
    machine_id         TEXT    NOT NULL,
    server_instance    TEXT    NOT NULL,
    pane_id            TEXT    NOT NULL,
    agent_session_id   TEXT    NOT NULL,
    execution_identity TEXT    NOT NULL,
    grant_digest       TEXT    NOT NULL,
    proof_ref          TEXT    REFERENCES evidence (evidence_id),
    verified_at        TEXT,
    UNIQUE (role_id, epoch),
    CHECK ((proof_ref IS NULL) = (verified_at IS NULL))
) STRICT;

CREATE UNIQUE INDEX bindings_current_role ON bindings (role_id) WHERE current = 1;
CREATE UNIQUE INDEX bindings_current_pane ON bindings (machine_id, server_instance, pane_id) WHERE current = 1;
CREATE UNIQUE INDEX bindings_current_session ON bindings (machine_id, server_instance, agent_session_id) WHERE current = 1;

CREATE TABLE successions (
    predecessor_id TEXT PRIMARY KEY REFERENCES roles (role_id),
    successor_id   TEXT NOT NULL UNIQUE REFERENCES roles (role_id),
    CHECK (predecessor_id <> successor_id)
) STRICT;

-- Tasks, assignments and holds. A Worker is one assignment of one task:
-- one task per Worker, and one current assignment per task.

CREATE TABLE tasks (
    task_id        TEXT    PRIMARY KEY,
    parent_role_id TEXT    NOT NULL,
    scope_revision INTEGER CHECK (scope_revision >= 1),
    task_state     TEXT    NOT NULL CHECK (task_state IN ('open', 'completed', 'cancelled'))
) STRICT;

CREATE TABLE workers (
    role_id          TEXT    PRIMARY KEY,
    kind             TEXT    NOT NULL DEFAULT 'worker' CHECK (kind = 'worker'),
    mode             TEXT    NOT NULL CHECK (mode IN ('research', 'scratch', 'implementation')),
    task_id          TEXT    NOT NULL REFERENCES tasks (task_id),
    epoch            INTEGER NOT NULL CHECK (epoch >= 1),
    current          INTEGER NOT NULL CHECK (current IN (0, 1)),
    execution_state  TEXT    NOT NULL CHECK (execution_state IN ('unknown', 'starting', 'running', 'quiescent', 'exited', 'lost')),
    report_state     TEXT    NOT NULL CHECK (report_state IN ('none', 'pending_import', 'committed')),
    collection_state TEXT    NOT NULL CHECK (collection_state IN ('pending', 'collected')),
    park_revision    INTEGER NOT NULL CHECK (park_revision >= 0),
    park_reason      TEXT,
    UNIQUE (task_id, epoch),
    FOREIGN KEY (role_id, kind) REFERENCES roles (role_id, kind)
) STRICT;

CREATE UNIQUE INDEX workers_current_task ON workers (task_id) WHERE current = 1;

-- Resources, dependencies and reservations.

CREATE TABLE resources (
    resource_id      TEXT    PRIMARY KEY,
    machine_id       TEXT    NOT NULL,
    kind             TEXT    NOT NULL,
    backend_identity TEXT    NOT NULL,
    owner_role_id    TEXT    REFERENCES roles (role_id),
    revision         INTEGER NOT NULL CHECK (revision >= 1)
) STRICT;

CREATE TABLE resource_dependencies (
    resource_id   TEXT NOT NULL REFERENCES resources (resource_id),
    depends_on_id TEXT NOT NULL REFERENCES resources (resource_id),
    PRIMARY KEY (resource_id, depends_on_id),
    CHECK (resource_id <> depends_on_id)
) STRICT;

CREATE TABLE reservations (
    reservation_id TEXT    PRIMARY KEY,
    kind           TEXT    NOT NULL CHECK (kind IN ('pane', 'checkout_path', 'repo_ref', 'slot')),
    key            TEXT    NOT NULL,
    resource_id    TEXT    REFERENCES resources (resource_id),
    active         INTEGER NOT NULL CHECK (active IN (0, 1))
) STRICT;

CREATE UNIQUE INDEX reservations_active ON reservations (kind, key) WHERE active = 1;

-- Operations.

CREATE TABLE operations (
    operation_id TEXT    PRIMARY KEY,
    principal    TEXT    NOT NULL,
    op_key       TEXT    NOT NULL,
    fingerprint  TEXT    NOT NULL,
    generation   INTEGER CHECK (generation >= 1),
    revision     INTEGER NOT NULL CHECK (revision >= 1),
    receipt      TEXT,
    UNIQUE (principal, op_key)
) STRICT;

CREATE TABLE operation_steps (
    operation_id   TEXT    NOT NULL REFERENCES operations (operation_id),
    seq            INTEGER NOT NULL CHECK (seq >= 1),
    correlation_id TEXT    NOT NULL,
    PRIMARY KEY (operation_id, seq)
) STRICT;

-- Queues, entries, cursors and imports. Entries above ack_seq are unread;
-- a queue has at most one issued batch.

CREATE TABLE queues (
    queue_id         TEXT    PRIMARY KEY,
    receiver_role_id TEXT    NOT NULL REFERENCES roles (role_id),
    ack_seq          INTEGER NOT NULL CHECK (ack_seq >= 0),
    cursor_authority TEXT,
    issued_batch_id  TEXT    UNIQUE,
    issued_through   INTEGER,
    CHECK ((issued_batch_id IS NULL) = (issued_through IS NULL)),
    CHECK (issued_through IS NULL OR issued_through > ack_seq)
) STRICT;

CREATE TABLE queue_entries (
    queue_id        TEXT    NOT NULL REFERENCES queues (queue_id),
    seq             INTEGER NOT NULL CHECK (seq >= 1),
    source_store_id TEXT    NOT NULL,
    origin_id       TEXT    NOT NULL,
    occurred_at     TEXT    NOT NULL,
    PRIMARY KEY (queue_id, seq),
    UNIQUE (source_store_id, origin_id)
) STRICT;

-- Decisions and observations.

CREATE TABLE decisions (
    decision_id TEXT    PRIMARY KEY,
    kind        TEXT    NOT NULL CHECK (kind IN ('blocker', 'question', 'approval', 'handoff', 'review', 'route_hold', 'incident')),
    revision    INTEGER NOT NULL CHECK (revision >= 1),
    open        INTEGER NOT NULL CHECK (open IN (0, 1))
) STRICT;

-- The last observation of a binding epoch.
CREATE TABLE observations (
    binding_id      TEXT    PRIMARY KEY REFERENCES bindings (binding_id),
    execution_state TEXT    NOT NULL CHECK (execution_state IN ('unknown', 'starting', 'running', 'quiescent', 'exited', 'lost')),
    complete        INTEGER NOT NULL CHECK (complete IN (0, 1)),
    observed_at     TEXT    NOT NULL
) STRICT;

-- The last health sample of each service. No row means unknown.
CREATE TABLE health_samples (
    component  TEXT PRIMARY KEY CHECK (component IN ('patrol', 'wake', 'import')),
    state      TEXT NOT NULL CHECK (state IN ('unknown', 'healthy', 'degraded', 'unavailable')),
    sampled_at TEXT NOT NULL
) STRICT;
