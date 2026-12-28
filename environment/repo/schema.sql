-- schedd core schema (PostgreSQL 16). Synthetic test data only.
CREATE TABLE IF NOT EXISTS tenants (
    id text PRIMARY KEY,
    max_concurrency integer NOT NULL CHECK (max_concurrency > 0),
    in_use integer NOT NULL DEFAULT 0 CHECK (in_use >= 0)
);

CREATE TABLE IF NOT EXISTS workflows (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants(id),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS tasks (
    id text PRIMARY KEY,
    workflow_id text NOT NULL REFERENCES workflows(id),
    tenant_id text NOT NULL REFERENCES tenants(id),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','ready','running','retrying','succeeded','failed','skipped')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer NOT NULL DEFAULT 3 CHECK (max_attempts > 0),
    next_attempt_at timestamptz,
    lease_owner text,
    lease_token bigint NOT NULL DEFAULT 0,
    lease_expires_at timestamptz,
    last_error text,
    finished_at timestamptz
);

CREATE TABLE IF NOT EXISTS task_deps (
    task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    depends_on text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    PRIMARY KEY (task_id, depends_on),
    CHECK (task_id <> depends_on)
);

CREATE TABLE IF NOT EXISTS task_runs (
    id bigserial PRIMARY KEY,
    task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    attempt integer NOT NULL,
    lease_token bigint NOT NULL,
    effect_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS tasks_schedulable_idx ON tasks (status, next_attempt_at);
CREATE INDEX IF NOT EXISTS tasks_lease_expiry_idx ON tasks (lease_expires_at) WHERE status = 'running';
