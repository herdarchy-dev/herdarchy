-- +goose Up
-- Schema 9: role_turns records that a turn of the session ended on an
-- Interrupt since one last ended with a Stop (interrupted), and that the
-- waiter woke the session at its limit while interrupted was set (rearm).
-- The turn that this wake starts is shown no mail and keeps the mark, so
-- the mail that the user's Esc left unread stays unread past the limit.

ALTER TABLE role_turns ADD COLUMN interrupted INTEGER NOT NULL DEFAULT 0 CHECK (interrupted IN (0, 1));
ALTER TABLE role_turns ADD COLUMN rearm INTEGER NOT NULL DEFAULT 0 CHECK (rearm IN (0, 1));
