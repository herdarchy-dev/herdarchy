-- +goose Up
-- Schema 12: role_turns records that the last turn ended with background
-- work of the session still running (background), as the Claude Code Stop
-- input lists it. Claude Code wakes the session when that work ends, so
-- the mail sweep does not find the role silent meanwhile.

ALTER TABLE role_turns ADD COLUMN background INTEGER NOT NULL DEFAULT 0 CHECK (background IN (0, 1));
