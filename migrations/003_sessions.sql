CREATE TABLE hel_sessions (
    id text PRIMARY KEY,
    actor_id text NOT NULL,
    actor_role text NOT NULL,
    expires_at timestamptz NOT NULL
);

CREATE INDEX hel_sessions_expires ON hel_sessions (expires_at);
