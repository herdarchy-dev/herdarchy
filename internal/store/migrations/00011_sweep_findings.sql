-- +goose Up
ALTER TABLE mail_watch RENAME TO mail_watch_v10;
CREATE TABLE mail_watch (
    message_id TEXT    NOT NULL REFERENCES messages (message_id),
    cause      TEXT    NOT NULL CHECK (cause IN ('gone', 'silent', 'past_due', 'unread', 'user_ask', 'blocked', 'hook_failure')),
    passes     INTEGER NOT NULL CHECK (passes >= 1),
    PRIMARY KEY (message_id, cause)
) STRICT;
INSERT INTO mail_watch (message_id, cause, passes) SELECT message_id, cause, passes FROM mail_watch_v10;
DROP TABLE mail_watch_v10;
