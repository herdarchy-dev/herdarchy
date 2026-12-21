-- +goose Up
-- Schema 13: record role aliases and permit message addresses to move only
-- while the corresponding rename is applying.

ALTER TABLE roles ADD COLUMN project TEXT NOT NULL DEFAULT '';

CREATE TABLE role_renames (
	rename_id INTEGER PRIMARY KEY,
	old_role  TEXT NOT NULL CHECK (old_role <> ''),
	new_role  TEXT NOT NULL CHECK (new_role <> '' AND new_role <> old_role),
    state     TEXT NOT NULL CHECK (state IN ('applying', 'applied', 'aborted')),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX role_renames_applying_old ON role_renames(old_role) WHERE state='applying';
CREATE UNIQUE INDEX role_renames_applied_old ON role_renames(old_role) WHERE state='applied';
CREATE UNIQUE INDEX role_renames_applied_new ON role_renames(new_role) WHERE state='applied';

DROP TRIGGER messages_fixed_fields;

-- +goose StatementBegin
CREATE TRIGGER messages_fixed_fields
BEFORE UPDATE OF seq, message_id, kind, re, body, wakes, sent_at, task_id ON messages
BEGIN
    SELECT RAISE(ABORT, 'only message state, due time and an applying role rename may change');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER messages_role_rename
BEFORE UPDATE OF sender, recipient ON messages
WHEN (OLD.sender <> NEW.sender AND NOT EXISTS (
        SELECT 1 FROM role_renames
        WHERE old_role = OLD.sender AND new_role = NEW.sender AND state = 'applying'
     )) OR (OLD.recipient <> NEW.recipient AND NOT EXISTS (
        SELECT 1 FROM role_renames
        WHERE old_role = OLD.recipient AND new_role = NEW.recipient AND state = 'applying'
     ))
BEGIN
    SELECT RAISE(ABORT, 'message roles may change only during an applying rename');
END;
-- +goose StatementEnd
