CREATE TABLE automerge_runs (
    id bigserial PRIMARY KEY,
    started_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    repository text NOT NULL,
    rule_name text NOT NULL,
    source_branch text NOT NULL,
    destination_branch text NOT NULL,
    source_sha text NOT NULL DEFAULT '',
    destination_sha_before text NOT NULL DEFAULT '',
    destination_sha_after text NOT NULL DEFAULT '',
    outcome text NOT NULL CHECK (outcome IN ('merged','up_to_date','conflict_pr_created','conflict_pr_reused','error')),
    conflict_branch text NOT NULL DEFAULT '',
    pr_number bigint NOT NULL DEFAULT 0,
    pr_url text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT '',
    trigger_source text NOT NULL CHECK (trigger_source IN ('push','manual')),
    delivery_id uuid,
    duration_ms bigint NOT NULL DEFAULT 0
);
CREATE INDEX automerge_runs_started_at_idx ON automerge_runs (started_at DESC);
CREATE INDEX automerge_runs_repo_started_idx ON automerge_runs (repository, started_at DESC);
CREATE INDEX automerge_runs_outcome_idx ON automerge_runs (outcome, started_at DESC);
CREATE INDEX automerge_runs_rule_idx ON automerge_runs (repository, rule_name, started_at DESC);
