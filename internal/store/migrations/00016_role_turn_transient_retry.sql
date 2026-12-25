-- +goose Up
ALTER TABLE role_turns ADD COLUMN retry_count INTEGER NOT NULL DEFAULT 0 CHECK (retry_count >= 0);
ALTER TABLE role_turns ADD COLUMN retry_after TEXT;
