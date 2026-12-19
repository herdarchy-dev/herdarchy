-- +goose Up
-- Schema 10: independent review verdicts bound to (git_common_dir, head_sha)
-- for pre-push, decision ask --operation merge, and gh pr merge enforcement.

CREATE TABLE reviews (
    review_id            TEXT NOT NULL PRIMARY KEY CHECK (review_id <> ''),
    git_common_dir       TEXT NOT NULL CHECK (git_common_dir <> ''),
    branch               TEXT NOT NULL DEFAULT '',
    base_sha             TEXT NOT NULL DEFAULT '',
    head_sha             TEXT NOT NULL CHECK (head_sha <> ''),
    pr_ref               TEXT NOT NULL DEFAULT '',
    pr_body_hash         TEXT NOT NULL DEFAULT '',
    backend              TEXT NOT NULL CHECK (backend <> ''),
    model                TEXT NOT NULL DEFAULT '',
    verdict              TEXT NOT NULL CHECK (verdict IN ('ACCEPT', 'REJECT')),
    deletion_opportunity TEXT NOT NULL DEFAULT '',
    findings_json        TEXT NOT NULL DEFAULT '[]',
    criteria_hash        TEXT NOT NULL DEFAULT '',
    created_at           TEXT NOT NULL
) STRICT;

CREATE INDEX reviews_repo_head ON reviews (git_common_dir, head_sha, created_at);
CREATE INDEX reviews_repo_branch_time ON reviews (git_common_dir, branch, created_at);
CREATE INDEX reviews_head_time ON reviews (head_sha, created_at);
