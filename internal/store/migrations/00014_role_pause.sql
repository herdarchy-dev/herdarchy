-- +goose Up
-- Schema 14: optional generic timed pause window on roles.

ALTER TABLE roles ADD COLUMN paused_until TEXT;
ALTER TABLE roles ADD COLUMN pause_reason TEXT NOT NULL DEFAULT '';
