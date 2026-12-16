-- +goose Up
-- Schema 3: the mail sweep. Each row is a cause that held for a message in
-- the last sweep pass, with the passes in a row in which it has held. A row
-- that stops holding is deleted, so its count starts again at 1.

CREATE TABLE mail_watch (
    message_id TEXT    NOT NULL REFERENCES messages (message_id),
    cause      TEXT    NOT NULL CHECK (cause IN ('gone', 'silent', 'past_due', 'unread')),
    first_seen TEXT    NOT NULL,
    passes     INTEGER NOT NULL CHECK (passes >= 1),
    PRIMARY KEY (message_id, cause)
) STRICT;
