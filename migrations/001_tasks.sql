CREATE TABLE hel_tasks (
    id text PRIMARY KEY,
    creator text NOT NULL,
    idempotency_key text,
    fingerprint text NOT NULL,
    created_at timestamptz NOT NULL,
    due_at timestamptz,
    version integer NOT NULL CHECK (version > 0),
    payload jsonb NOT NULL,
    UNIQUE (creator, idempotency_key)
);

CREATE INDEX hel_tasks_created ON hel_tasks (created_at DESC, id DESC);
CREATE INDEX hel_tasks_creator ON hel_tasks (creator, created_at DESC, id DESC);
CREATE INDEX hel_tasks_due ON hel_tasks (due_at) WHERE due_at IS NOT NULL;

CREATE TABLE hel_webhooks (
    task_id text PRIMARY KEY REFERENCES hel_tasks (id),
    available_at timestamptz NOT NULL,
    attempt integer NOT NULL DEFAULT 0
);

CREATE INDEX hel_webhooks_due ON hel_webhooks (available_at, task_id);
