CREATE TABLE hel_webhooks (
    task_id text PRIMARY KEY REFERENCES hel_tasks (id),
    available_at timestamptz NOT NULL,
    attempt integer NOT NULL DEFAULT 0,
    destination text,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX hel_webhooks_active ON hel_webhooks (destination, available_at, task_id)
    WHERE attempt < 12;
CREATE INDEX hel_webhooks_age ON hel_webhooks (created_at);
