CREATE TABLE hel_tasks (
    id text PRIMARY KEY,
    creator text NOT NULL,
    idempotency_key text,
    fingerprint text NOT NULL,
    created_at timestamptz NOT NULL,
    due_at timestamptz,
    version integer NOT NULL CHECK (version > 0),
    payload jsonb NOT NULL,
    status text GENERATED ALWAYS AS (payload->>'status') STORED,
    kind text GENERATED ALWAYS AS (payload->>'kind') STORED,
    assignee text GENERATED ALWAYS AS (COALESCE(payload->>'assignee', '')) STORED,
    context_id text GENERATED ALWAYS AS (COALESCE(payload->>'context_id', '')) STORED,
    UNIQUE (creator, idempotency_key)
);

CREATE INDEX hel_tasks_created ON hel_tasks (created_at DESC, id DESC);
CREATE INDEX hel_tasks_creator ON hel_tasks (creator, created_at DESC, id DESC);
CREATE INDEX hel_tasks_due ON hel_tasks (due_at) WHERE due_at IS NOT NULL;
CREATE INDEX hel_tasks_open_creator ON hel_tasks (creator)
    WHERE status IN ('pending', 'assigned', 'in_progress');
CREATE INDEX hel_tasks_status_created ON hel_tasks (status, created_at DESC, id DESC);
CREATE INDEX hel_tasks_assignee_open ON hel_tasks (assignee, created_at DESC, id DESC)
    WHERE status IN ('assigned', 'in_progress');
CREATE INDEX hel_tasks_context ON hel_tasks (context_id, created_at DESC, id DESC);
