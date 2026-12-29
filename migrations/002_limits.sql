CREATE INDEX hel_tasks_open_creator ON hel_tasks (creator)
    WHERE payload->>'status' IN ('pending','assigned','in_progress');

-- Legacy rows have no provable destination. Never send them automatically.
ALTER TABLE hel_webhooks
    ADD COLUMN destination text,
    ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();

CREATE INDEX hel_webhooks_active ON hel_webhooks (destination, available_at, task_id)
    WHERE attempt < 12;
CREATE INDEX hel_webhooks_age ON hel_webhooks (created_at);
