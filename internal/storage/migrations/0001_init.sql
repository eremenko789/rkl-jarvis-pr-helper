CREATE TABLE webhook_deliveries (
    id uuid PRIMARY KEY,
    received_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    http_status smallint NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('accepted', 'rejected')),
    reject_reason text NOT NULL DEFAULT '',
    event_header text NOT NULL DEFAULT '',
    remote_addr text NOT NULL DEFAULT '',
    request_headers jsonb NOT NULL DEFAULT '{}'::jsonb,
    request_body text NOT NULL DEFAULT '',
    repository text NOT NULL DEFAULT '',
    organization text NOT NULL DEFAULT '',
    action text NOT NULL DEFAULT '',
    pr_number bigint NOT NULL DEFAULT 0,
    sender text NOT NULL DEFAULT '',
    processing_status text NOT NULL DEFAULT '' CHECK (processing_status IN ('', 'processed', 'ignored')),
    ignored_reason text NOT NULL DEFAULT '' CHECK (ignored_reason IN ('', 'empty_repository', 'unconfigured_repository', 'disabled_repository')),
    duration_ms bigint NOT NULL DEFAULT 0
);

CREATE INDEX webhook_deliveries_received_at_idx ON webhook_deliveries (received_at DESC);
CREATE INDEX webhook_deliveries_org_repo_received_idx ON webhook_deliveries (organization, repository, received_at DESC);
CREATE INDEX webhook_deliveries_outcome_received_idx ON webhook_deliveries (outcome, received_at);
CREATE INDEX webhook_deliveries_repo_pr_idx ON webhook_deliveries (repository, pr_number);
CREATE INDEX webhook_deliveries_processing_status_idx ON webhook_deliveries (processing_status);

CREATE TABLE webhook_check_results (
    id bigserial PRIMARY KEY,
    delivery_id uuid NOT NULL REFERENCES webhook_deliveries(id) ON DELETE CASCADE,
    name text NOT NULL,
    type text NOT NULL,
    context text NOT NULL DEFAULT '',
    outcome text NOT NULL CHECK (outcome IN ('success', 'failure', 'error')),
    description text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT '',
    duration_ms bigint NOT NULL DEFAULT 0
);

CREATE INDEX webhook_check_results_delivery_idx ON webhook_check_results (delivery_id);

CREATE TABLE webhook_trigger_results (
    id bigserial PRIMARY KEY,
    delivery_id uuid NOT NULL REFERENCES webhook_deliveries(id) ON DELETE CASCADE,
    name text NOT NULL,
    type text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('success', 'failure', 'error')),
    job_name text NOT NULL DEFAULT '',
    job_url text NOT NULL DEFAULT '',
    comment_body text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT '',
    duration_ms bigint NOT NULL DEFAULT 0
);

CREATE INDEX webhook_trigger_results_delivery_idx ON webhook_trigger_results (delivery_id);

CREATE TABLE gitea_organizations (
    name text PRIMARY KEY,
    synced_at timestamptz NOT NULL
);

CREATE TABLE gitea_repositories (
    full_name text PRIMARY KEY,
    owner text NOT NULL,
    name text NOT NULL,
    html_url text NOT NULL DEFAULT '',
    archived boolean NOT NULL DEFAULT false,
    synced_at timestamptz NOT NULL
);

CREATE INDEX gitea_repositories_owner_idx ON gitea_repositories (owner);

CREATE TABLE gitea_sync_state (
    id smallint PRIMARY KEY CHECK (id = 1),
    last_attempt_at timestamptz,
    last_success_at timestamptz,
    status text NOT NULL DEFAULT '',
    error text NOT NULL DEFAULT ''
);
