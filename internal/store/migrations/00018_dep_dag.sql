-- +goose NO TRANSACTION
-- +goose Up
-- Schema 18: dependency DAG and waiting messages.
PRAGMA foreign_keys = OFF;
BEGIN IMMEDIATE;
CREATE TEMP TABLE messages_copy AS SELECT * FROM messages;
DROP TABLE messages;
CREATE TABLE messages (
 seq INTEGER PRIMARY KEY, message_id TEXT NOT NULL UNIQUE CHECK (message_id <> ''),
 sender TEXT NOT NULL CHECK (sender <> ''), recipient TEXT NOT NULL CHECK (recipient <> ''),
 kind TEXT NOT NULL CHECK (kind IN ('ask','forward','reply','note')), re TEXT REFERENCES messages(message_id),
 task_id TEXT CHECK (task_id <> ''), body TEXT NOT NULL CHECK (body <> ''), wakes INTEGER NOT NULL CHECK (wakes IN (0,1)),
 due TEXT, due_after_sec INTEGER CHECK (due_after_sec > 0),
 state TEXT NOT NULL CHECK (state IN ('sent','delivered','waiting','answered','closed')), sent_at TEXT NOT NULL,
 CHECK (sender <> recipient),
 CHECK (state = 'waiting' OR kind = 'reply' OR (due IS NOT NULL) = (kind IN ('ask','forward') AND recipient <> 'user')),
 CHECK (kind = 'note' OR wakes = 1), CHECK (kind NOT IN ('reply','forward') OR re IS NOT NULL),
 CHECK (state <> 'answered' OR kind IN ('ask','forward')),
 CHECK (recipient <> 'user' OR (sender = 'meta' AND kind IN ('ask','forward','note'))),
 CHECK (sender <> 'user' OR (recipient = 'meta' AND kind = 'reply')),
 CHECK (state <> 'waiting' OR (kind IN ('ask','forward') AND recipient <> 'user' AND due IS NULL AND due_after_sec > 0))
) STRICT;
INSERT INTO messages(seq,message_id,sender,recipient,kind,re,task_id,body,wakes,due,state,sent_at)
 SELECT seq,message_id,sender,recipient,kind,re,task_id,body,wakes,due,state,sent_at FROM messages_copy;
DROP TABLE messages_copy;
CREATE INDEX messages_unread ON messages(recipient) WHERE state='sent';
CREATE INDEX messages_open ON messages(recipient) WHERE state IN ('sent','delivered','waiting') AND kind IN ('ask','forward');
-- +goose StatementBegin
CREATE TRIGGER messages_never_deleted BEFORE DELETE ON messages BEGIN SELECT RAISE(ABORT,'messages are never deleted'); END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER messages_fixed_fields BEFORE UPDATE OF seq,message_id,kind,re,body,wakes,sent_at,task_id,due_after_sec ON messages
 BEGIN SELECT RAISE(ABORT,'only message state, due time and an applying role rename may change'); END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER messages_role_rename BEFORE UPDATE OF sender,recipient ON messages
 WHEN (OLD.sender<>NEW.sender AND NOT EXISTS(SELECT 1 FROM role_renames WHERE old_role=OLD.sender AND new_role=NEW.sender AND state='applying'))
 OR (OLD.recipient<>NEW.recipient AND NOT EXISTS(SELECT 1 FROM role_renames WHERE old_role=OLD.recipient AND new_role=NEW.recipient AND state='applying'))
 BEGIN SELECT RAISE(ABORT,'message roles may change only during an applying rename'); END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER messages_state_moves_forward BEFORE UPDATE OF state ON messages
 WHEN NOT ((OLD.state='sent' AND NEW.state IN ('delivered','closed'))
 OR (OLD.state='waiting' AND NEW.state IN ('sent','closed'))
 OR (OLD.state='delivered' AND NEW.state IN ('answered','closed'))
 OR (OLD.state='delivered' AND NEW.state='sent' AND OLD.kind IN ('ask','forward')))
 BEGIN SELECT RAISE(ABORT,'a message state only moves forward'); END;
-- +goose StatementEnd
CREATE TEMP TABLE message_events_copy AS SELECT * FROM message_events;
DROP TABLE message_events;
CREATE TABLE message_events (
 event_id INTEGER PRIMARY KEY, message_id TEXT NOT NULL REFERENCES messages(message_id),
 state TEXT NOT NULL CHECK (state IN ('sent','delivered','waiting','answered','closed')),
 at TEXT NOT NULL, actor TEXT NOT NULL CHECK (actor <> '')
) STRICT;
INSERT INTO message_events SELECT * FROM message_events_copy;
DROP TABLE message_events_copy;
CREATE INDEX message_events_message ON message_events(message_id);
-- +goose StatementBegin
CREATE TRIGGER message_events_append_only_update BEFORE UPDATE ON message_events BEGIN SELECT RAISE(ABORT,'message_events is append-only'); END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER message_events_append_only_delete BEFORE DELETE ON message_events BEGIN SELECT RAISE(ABORT,'message_events is append-only'); END;
-- +goose StatementEnd
ALTER TABLE mail_watch RENAME TO mail_watch_v17;
CREATE TABLE mail_watch (
 message_id TEXT NOT NULL REFERENCES messages(message_id),
 cause TEXT NOT NULL CHECK (cause IN ('gone','silent','past_due','unread','user_ask','blocked','hook_failure','dep_failed')),
 passes INTEGER NOT NULL CHECK (passes >= 1), PRIMARY KEY(message_id,cause)
) STRICT;
INSERT INTO mail_watch SELECT * FROM mail_watch_v17;
DROP TABLE mail_watch_v17;
CREATE TABLE dep_edges (
 edge_id TEXT PRIMARY KEY CHECK (edge_id <> ''),
 consumer_kind TEXT NOT NULL CHECK (consumer_kind IN ('ask','task','pr','decision','evidence')), consumer_ref TEXT NOT NULL CHECK (consumer_ref <> ''),
 provider_kind TEXT NOT NULL CHECK (provider_kind IN ('ask','task','pr','decision','evidence')), provider_ref TEXT NOT NULL CHECK (provider_ref <> ''),
 condition TEXT NOT NULL CHECK (condition <> ''), state TEXT NOT NULL CHECK (state IN ('pending','satisfied','failed')),
 bound_fingerprint TEXT, created_by TEXT NOT NULL CHECK (created_by <> ''), created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 UNIQUE(consumer_ref,provider_ref,condition)
) STRICT;
CREATE INDEX dep_edges_provider ON dep_edges(provider_ref);
CREATE TABLE dep_observations (
 provider_ref TEXT PRIMARY KEY CHECK (provider_ref <> ''), observed INTEGER NOT NULL CHECK (observed IN (0,1)),
 fingerprint TEXT, detail TEXT NOT NULL, checked_at TEXT NOT NULL
) STRICT;
COMMIT;
PRAGMA foreign_keys = ON;
