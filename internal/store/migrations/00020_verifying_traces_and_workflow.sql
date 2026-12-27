-- +goose Up
-- Schema 20: dependency fingerprint snapshots and per-role workflow policy.
ALTER TABLE evidence ADD COLUMN deps_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE reviews ADD COLUMN deps_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE decisions ADD COLUMN deps_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE roles ADD COLUMN workflow TEXT NOT NULL DEFAULT '' CHECK (workflow IN ('', 'impl-review', 'impl-review-pr'));
ALTER TABLE roles ADD COLUMN max_rework INTEGER NOT NULL DEFAULT 0 CHECK (max_rework >= 0);
