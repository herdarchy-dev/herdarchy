-- +goose Up
-- Schema 4: the ID of the running turn in role_turns (prompt_id in Claude
-- Code, turn_id in Codex), so a new turn is told from a message typed inside
-- the running turn, and a StopFailure or blocking Stop knows whether
-- start_event belongs to its turn.

ALTER TABLE role_turns ADD COLUMN turn_id TEXT CHECK (turn_id <> '');
