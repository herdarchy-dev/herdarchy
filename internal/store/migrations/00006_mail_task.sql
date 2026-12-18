-- +goose Up
-- Schema 6: optional immutable task_id on messages.

ALTER TABLE messages ADD COLUMN task_id TEXT CHECK (task_id <> '');

DROP TRIGGER messages_fixed_fields;

-- +goose StatementBegin
CREATE TRIGGER messages_fixed_fields
BEFORE UPDATE OF seq, message_id, sender, recipient, kind, re, body, wakes, sent_at, task_id ON messages
BEGIN
    SELECT RAISE(ABORT, 'only the state and due time of a message change');
END;
-- +goose StatementEnd
