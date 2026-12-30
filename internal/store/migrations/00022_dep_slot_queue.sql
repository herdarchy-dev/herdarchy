-- +goose Up
-- Schema 22: allow slot references only as dependency providers.
DROP INDEX dep_edges_provider;
ALTER TABLE dep_edges RENAME TO dep_edges_v21;
CREATE TABLE dep_edges (
 edge_id TEXT PRIMARY KEY CHECK (edge_id <> ''),
 consumer_kind TEXT NOT NULL CHECK (consumer_kind IN ('ask','task','pr','decision','evidence')), consumer_ref TEXT NOT NULL CHECK (consumer_ref <> ''),
 provider_kind TEXT NOT NULL CHECK (provider_kind IN ('ask','task','pr','decision','evidence','slot')), provider_ref TEXT NOT NULL CHECK (provider_ref <> ''),
 condition TEXT NOT NULL CHECK (condition <> ''), state TEXT NOT NULL CHECK (state IN ('pending','satisfied','failed')),
 bound_fingerprint TEXT, created_by TEXT NOT NULL CHECK (created_by <> ''), created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 UNIQUE(consumer_ref,provider_ref,condition)
) STRICT;
INSERT INTO dep_edges SELECT * FROM dep_edges_v21;
DROP TABLE dep_edges_v21;
CREATE INDEX dep_edges_provider ON dep_edges(provider_ref);
