-- +goose Up
-- Schema 15: permit reversible role rename aliases.

DROP INDEX IF EXISTS role_renames_applied_new;
