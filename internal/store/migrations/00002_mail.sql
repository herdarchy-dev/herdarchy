-- +goose Up
-- Schema 2: mail between roles. A message is addressed by role name, never
-- by pane or session. Messages are never deleted; only their state and due
-- time change, and every state change is appended to message_events.

CREATE TABLE messages (
    -- seq is the order of arrival in this store.
    seq        INTEGER PRIMARY KEY,
    message_id TEXT    NOT NULL UNIQUE CHECK (message_id <> ''),
    sender     TEXT    NOT NULL CHECK (sender <> ''),
    recipient  TEXT    NOT NULL CHECK (recipient <> ''),
    -- ask needs an answer; reply answers an ask; note needs no answer.
    kind       TEXT    NOT NULL CHECK (kind IN ('ask', 'reply', 'note')),
    re         TEXT    REFERENCES messages (message_id),
    body       TEXT    NOT NULL CHECK (body <> ''),
    -- wakes: an idle recipient is woken for this message.
    wakes      INTEGER NOT NULL CHECK (wakes IN (0, 1)),
    -- due: an ask is to be answered by then. A reply to meta
    -- or a lead carries one too: it is to be closed or acted on by then.
    due        TEXT,
    state      TEXT    NOT NULL CHECK (state IN ('sent', 'delivered', 'answered', 'closed')),
    sent_at    TEXT    NOT NULL,
    CHECK (sender <> recipient),
    CHECK (kind = 'reply' OR (due IS NOT NULL) = (kind = 'ask')),
    CHECK (kind = 'note' OR wakes = 1),
    CHECK (kind <> 'reply' OR re IS NOT NULL),
    CHECK (state <> 'answered' OR kind = 'ask')
) STRICT;

CREATE INDEX messages_unread ON messages (recipient) WHERE state = 'sent';
CREATE INDEX messages_open ON messages (recipient) WHERE state IN ('sent', 'delivered') AND kind = 'ask';

-- Every state change of a message, and every time an ask that was set aside
-- is shown again.
CREATE TABLE message_events (
    event_id   INTEGER PRIMARY KEY,
    message_id TEXT    NOT NULL REFERENCES messages (message_id),
    state      TEXT    NOT NULL CHECK (state IN ('sent', 'delivered', 'answered', 'closed')),
    at         TEXT    NOT NULL,
    -- actor is the step that made the change, such as "mail send" or
    -- "hook:stop".
    actor      TEXT    NOT NULL CHECK (actor <> '')
) STRICT;

CREATE INDEX message_events_message ON message_events (message_id);

-- +goose StatementBegin
CREATE TRIGGER message_events_append_only_update BEFORE UPDATE ON message_events
BEGIN
    SELECT RAISE(ABORT, 'message_events is append-only');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER message_events_append_only_delete BEFORE DELETE ON message_events
BEGIN
    SELECT RAISE(ABORT, 'message_events is append-only');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER messages_never_deleted BEFORE DELETE ON messages
BEGIN
    SELECT RAISE(ABORT, 'messages are never deleted');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER messages_fixed_fields
BEFORE UPDATE OF seq, message_id, sender, recipient, kind, re, body, wakes, sent_at ON messages
BEGIN
    SELECT RAISE(ABORT, 'only the state and due time of a message change');
END;
-- +goose StatementEnd

-- A message is delivered before it is answered, and an answered or closed
-- message stays so. A delivered ask goes back to sent to be shown again.
-- +goose StatementBegin
CREATE TRIGGER messages_state_moves_forward BEFORE UPDATE OF state ON messages
WHEN NOT ((OLD.state = 'sent' AND NEW.state IN ('delivered', 'closed'))
       OR (OLD.state = 'delivered' AND NEW.state IN ('answered', 'closed'))
       OR (OLD.state = 'delivered' AND NEW.state = 'sent' AND OLD.kind = 'ask'))
BEGIN
    SELECT RAISE(ABORT, 'a message state only moves forward');
END;
-- +goose StatementEnd

-- The hooks keep, for each role, the Claude Code session they last ran in,
-- whether a turn of it runs, and the one ask that a Stop block showed the
-- turn: the end of that turn is filed on that ask and on no other.
-- prompt_id is the Claude Code prompt ID of the turn of the last Stop, and
-- stops counts the Stops of that turn; an Interrupt, a StopFailure or a new
-- session clears both. The turn that holds an ask is the one with that
-- prompt ID. filed is the ask that the turn with that prompt ID filed its
-- end on: when another Stop hook keeps the turn going, the last message of
-- each later Stop of the turn goes to that ask's sender as a note.
-- start_event is the last message event when the running turn started,
-- and 0 while no turn runs. wake_after_event is the mark that the last
-- turn of the session that ended on an API error or an Interrupt set,
-- while no turn of it has ended with a Stop since, and 0 otherwise: the
-- start_event of a turn that ended on an API error, and the last message
-- event at an Interrupt. Mail that became unread at or before it does not
-- wake the role. api_error says that in that time a turn of the session
-- ended on an API error.
CREATE TABLE role_turns (
    role       TEXT NOT NULL PRIMARY KEY CHECK (role <> ''),
    session    TEXT NOT NULL CHECK (session <> ''),
    turn       TEXT NOT NULL CHECK (turn IN ('idle', 'busy')),
    ask        TEXT REFERENCES messages (message_id),
    prompt_id  TEXT CHECK (prompt_id <> ''),
    stops      INTEGER NOT NULL DEFAULT 0 CHECK (stops >= 0),
    filed      TEXT REFERENCES messages (message_id),
    wake_after_event INTEGER NOT NULL DEFAULT 0 CHECK (wake_after_event >= 0),
    api_error  INTEGER NOT NULL DEFAULT 0 CHECK (api_error IN (0, 1)),
    start_event INTEGER NOT NULL DEFAULT 0 CHECK (start_event >= 0),
    changed_at TEXT NOT NULL,
    CHECK (ask IS NULL OR turn = 'busy' AND prompt_id IS NOT NULL),
    CHECK (stops = 0 OR prompt_id IS NOT NULL),
    CHECK (filed IS NULL OR ask IS NULL AND prompt_id IS NOT NULL)
) STRICT;

-- The Stop hook asks for a verdict on an ask at most once: each time it
-- does is recorded here.
CREATE TABLE verdict_requests (
    message_id TEXT NOT NULL PRIMARY KEY REFERENCES messages (message_id),
    at         TEXT NOT NULL
) STRICT;

-- +goose StatementBegin
CREATE TRIGGER verdict_requests_append_only_update BEFORE UPDATE ON verdict_requests
BEGIN
    SELECT RAISE(ABORT, 'verdict_requests is append-only');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER verdict_requests_append_only_delete BEFORE DELETE ON verdict_requests
BEGIN
    SELECT RAISE(ABORT, 'verdict_requests is append-only');
END;
-- +goose StatementEnd
