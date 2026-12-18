-- +goose NO TRANSACTION
-- +goose Up
-- Schema 5: forwarded questions, asks to the user, relay replies, user_ask
-- sweep cause, and meta turn tracking for unfiled answers to the user.

PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;

CREATE TEMP TABLE messages_copy AS SELECT * FROM messages;
DROP TABLE messages;

CREATE TABLE messages (
    seq        INTEGER PRIMARY KEY,
    message_id TEXT    NOT NULL UNIQUE CHECK (message_id <> ''),
    sender     TEXT    NOT NULL CHECK (sender <> ''),
    recipient  TEXT    NOT NULL CHECK (recipient <> ''),
    kind       TEXT    NOT NULL CHECK (kind IN ('ask', 'forward', 'reply', 'note')),
    re         TEXT    REFERENCES messages (message_id),
    body       TEXT    NOT NULL CHECK (body <> ''),
    wakes      INTEGER NOT NULL CHECK (wakes IN (0, 1)),
    due        TEXT,
    state      TEXT    NOT NULL CHECK (state IN ('sent', 'delivered', 'answered', 'closed')),
    sent_at    TEXT    NOT NULL,
    CHECK (sender <> recipient),
    CHECK (kind = 'reply' OR (due IS NOT NULL) = (kind IN ('ask', 'forward') AND recipient <> 'user')),
    CHECK (kind = 'note' OR wakes = 1),
    CHECK (kind NOT IN ('reply', 'forward') OR re IS NOT NULL),
    CHECK (state <> 'answered' OR kind IN ('ask', 'forward')),
    CHECK (recipient <> 'user' OR (sender = 'meta' AND kind IN ('ask', 'forward', 'note'))),
    CHECK (sender <> 'user' OR (recipient = 'meta' AND kind = 'reply'))
) STRICT;

INSERT INTO messages (seq, message_id, sender, recipient, kind, re, body, wakes, due, state, sent_at)
SELECT seq, message_id, sender, recipient, kind, re, body, wakes, due, state, sent_at
FROM messages_copy;
DROP TABLE messages_copy;

CREATE INDEX messages_unread ON messages (recipient) WHERE state = 'sent';
CREATE INDEX messages_open ON messages (recipient)
    WHERE state IN ('sent', 'delivered') AND kind IN ('ask', 'forward');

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

-- +goose StatementBegin
CREATE TRIGGER messages_state_moves_forward BEFORE UPDATE OF state ON messages
WHEN NOT ((OLD.state = 'sent' AND NEW.state IN ('delivered', 'closed'))
       OR (OLD.state = 'delivered' AND NEW.state IN ('answered', 'closed'))
       OR (OLD.state = 'delivered' AND NEW.state = 'sent' AND OLD.kind IN ('ask', 'forward')))
BEGIN
    SELECT RAISE(ABORT, 'a message state only moves forward');
END;
-- +goose StatementEnd

CREATE TABLE mail_watch_new (
    message_id TEXT    NOT NULL REFERENCES messages (message_id),
    cause      TEXT    NOT NULL CHECK (cause IN ('gone', 'silent', 'past_due', 'unread', 'user_ask')),
    passes     INTEGER NOT NULL CHECK (passes >= 1),
    PRIMARY KEY (message_id, cause)
) STRICT;

INSERT INTO mail_watch_new (message_id, cause, passes)
SELECT message_id, cause, passes FROM mail_watch;
DROP TABLE mail_watch;
ALTER TABLE mail_watch_new RENAME TO mail_watch;

ALTER TABLE role_turns ADD COLUMN user_spoke INTEGER NOT NULL DEFAULT 0 CHECK (user_spoke IN (0, 1));
ALTER TABLE role_turns ADD COLUMN user_answer_blocked INTEGER NOT NULL DEFAULT 0
    CHECK (user_answer_blocked IN (0, 1));

COMMIT;
PRAGMA foreign_keys = ON;
