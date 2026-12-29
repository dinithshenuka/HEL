# HEL — Human Execution Layer

HEL lets agents delegate work to people, request approvals, and retrieve structured results. One Go binary serves a browser queue, a Chi REST API, MCP tools and an A2A endpoint.

## Try it locally

With Go 1.26 or later, run the demo from this directory.

```sh
go run ./cmd/hel -demo
```

Open [the work queue](http://127.0.0.1:8080). The loopback demo signs you in as `alex.morgan` and seeds sample data. Restarting resets the queue. Demo credentials are public and only work in demo mode.

Submit an approval from another terminal.

```sh
curl -sS http://127.0.0.1:8080/v1/tasks \
  -H 'Authorization: Bearer demo-agent' \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: release-42' \
  -d '{"kind":"approval","title":"Publish release 42?","description":"Review the changelog and confirm readiness."}'
```

Refresh the queue, select the request, choose **Claim task**, then approve or reject it. Read the decision with the returned ID.

```sh
curl -sS -H 'Authorization: Bearer demo-agent' http://127.0.0.1:8080/v1/tasks/TASK_ID
```

HEL records the decision. The calling agent is responsible for any subsequent action.

## Task lifecycle

| Actor | Operation | Outcome |
| --- | --- | --- |
| Agent | Submit a task or approval | `pending` |
| Human | Claim pending work | `assigned` |
| Assignee | Start work | `in_progress` |
| Assignee | Complete an in-progress task with a nonempty JSON result | `completed` |
| Assignee | Approve a claimed approval | `approved` |
| Assignee | Reject claimed work with a reason | `rejected` |
| Submitting agent | Cancel open work | `cancelled` |
| HEL | Enforce an optional RFC3339 deadline | `expired` |

Agents see their own submissions. All human accounts share one queue. Each successful transition increments the version and records an actor and timestamp. Concurrent claims have a single winner. Terminal tasks are final.

## Agent interfaces

Send an agent bearer token on every request except discovery and health checks. Request bodies are limited to 1 MiB. Each authenticated account gets 5 requests per second per server, with a burst of 30. Each agent can have up to 100 open tasks across the database. REST returns 429 for either limit. A matching submission retry still works at the open-task limit.

- **REST** supports submission, listing, retrieval and actions. `GET /v1/tasks?limit=50&offset=0` returns `tasks` and the visible `total`, newest first. The limit defaults to 50 and accepts 1–100. The browser searches and filters within each page. Reuse the same `Idempotency-Key` and body when retrying a submission. Reusing a key for different input returns 409. See the [OpenAPI contract](api/openapi.yaml).
- **MCP** uses stateless Streamable HTTP at `/mcp`. Call `create_task` with a title and optional `description`, `kind`, `expires_at` and `idempotency_key`. Poll `get_task` or call `cancel_task` with `{"id":"TASK_ID"}`.
- **A2A** publishes a [local agent card](http://127.0.0.1:8080/.well-known/agent-card.json) and serves JSON-RPC at `/a2a` with `A2A-Version: 1.0`. Send text or a single data part matching the REST creation fields. The message ID deduplicates requests. Use `returnImmediately` for human work. Blocking calls return the current snapshot after 25 seconds. Use `GetTask`, `ListTasks` and `CancelTask` for follow-up. Streaming and per-request push subscriptions are disabled.

```sh
a2a send -a http://127.0.0.1:8080 --auth 'Bearer demo-agent' --async -o json 'Confirm the meeting room'
a2a task get -a http://127.0.0.1:8080 --auth 'Bearer demo-agent' -o json TASK_ID
```

## Persistent workspace

Provide a dedicated PostgreSQL database and a role that can create tables and indexes. HEL applies embedded migrations on startup. Set `DATABASE_URL` to your connection string. Generate distinct bearer tokens and keep the same values across restarts.

```sh
export AGENT_TOKEN="$(openssl rand -hex 32)"
export HUMAN_TOKEN="$(openssl rand -hex 32)"
export HEL_TOKENS="$(printf '{"agent":{"atlas":"%s"},"human":{"alex":"%s"}}' "$AGENT_TOKEN" "$HUMAN_TOKEN")"
go run ./cmd/hel
```

Use the value of `HUMAN_TOKEN` to sign in. Each role maps unique account IDs to tokens of at least 32 characters. IDs accept letters, digits, dots, underscores and hyphens, start with a letter or digit, and have a 64-character limit. HEL reserves `system`.

### Access and transport

The queue exchanges a human bearer token for a 30-minute HttpOnly, SameSite=Strict cookie. HTTPS also sets Secure and uses a host-only cookie prefix. Signing in again replaces that account's previous session on this server. Sessions live in memory, so use sticky routing with multiple replicas. Sign-out invalidates the session. REST clients can continue using bearer tokens directly.

For expiring credentials, set `HEL_TOKENS_FILE` to a private JSON file outside the repository. It takes precedence over `HEL_TOKENS`. Supply the same role maps under `tokens` and an RFC3339 expiration for each ID under `expires`. Generate the file with the exported tokens above and adjust the example dates before use.

```sh
export HEL_TOKENS_FILE="$HOME/.hel-credentials.json"
(umask 077 && printf '{"tokens":%s,"expires":{"atlas":"2030-01-01T00:00:00Z","alex":"2030-01-01T00:00:00Z"}}\n' "$HEL_TOKENS" > "$HEL_TOKENS_FILE")
```

To rotate or revoke a credential, replace the file and send SIGHUP to each HEL process. A successful reload invalidates all browser sessions. Invalid files leave the previous credentials active. Keep at least one account of each role. The original environment-only configuration uses static tokens and requires a restart for rotation.

HEL defaults to loopback HTTP. For a local TLS reverse proxy, keep HEL on loopback and set `HEL_BASE_URL` to the public HTTPS origin. For a direct external listener, also set `HEL_TLS_CERT` and `HEL_TLS_KEY` to the certificate chain and private key paths. The Docker image binds all container interfaces. Only the local Compose stack should use `HEL_LOCAL_CONTAINER=1`, which allows plaintext HTTP for a loopback origin. Keep the host port on loopback and the container network private.

### Local Docker Compose

Use the `HEL_TOKENS` export above, then run the following once to create a local database password and start HEL.

```sh
export HEL_ADMIN_PASSWORD="$(openssl rand -hex 32)"
export HEL_DB_PASSWORD="$(openssl rand -hex 32)"
docker compose up --build
```

Keep the same passwords and tokens for future starts. Compose stores PostgreSQL data in a named volume and publishes only HEL on [loopback](http://127.0.0.1:8080).

On a new volume, PostgreSQL creates the non-superuser `hel_app` with a dedicated schema for HEL migrations. Existing volumes skip initialization. Before upgrading an old volume, back it up and migrate the existing tables and schema ownership to the restricted role. Do not point HEL at an empty schema if you need the original queue.

### Optional webhook

Set `HEL_WEBHOOK_URL` to one trusted HTTPS endpoint for the entire workspace and `HEL_WEBHOOK_SECRET` to a secret of at least 32 bytes. HEL queues a POST of each terminal task in the same transaction as the state change. The receiver should check the timestamp, verify the signature over the raw bytes, deduplicate by task ID and return a 2xx response. Failed deliveries retry with exponential backoff capped at 1,024 seconds. The worker stops after 12 attempts or seven days. Outbox rows are bound to the exact configured URL by digest. Changing the URL leaves old deliveries paused. Stop all older workers before upgrading. Pre-upgrade rows without a known destination are quarantined. Review undeliverable rows with the query below. HEL removes outbox metadata older than 30 days in hourly batches of up to 1,000, preserving task history.

```sql
SELECT task_id, attempt, created_at, destination
FROM hel_webhooks
WHERE destination IS NULL OR attempt >= 12 OR created_at <= now() - interval '7 days';
```

| Header | Value |
| --- | --- |
| `Idempotency-Key` | Task ID |
| `X-HEL-Timestamp` | Unix time in seconds |
| `X-HEL-Signature` | `sha256=` followed by hex HMAC-SHA256 of `timestamp + "." + rawBody` |

## Build and test

```sh
go build -o bin/hel ./cmd/hel
go vet ./...
go test -race ./...
```

Set `HEL_TEST_DATABASE_URL` to a PostgreSQL URL to include the integration test. It creates and drops an isolated schema.

## Current project structure

```text
HEL/
├── .agents/skills/       Project-local coding skills
├── .gitignore
├── AGENTS.md             Instructions for coding agents
├── api/                  OpenAPI specification
├── cmd/hel/              Configuration and service startup
├── internal/
│   ├── tasks/            Lifecycle, approvals, audit events and demo store
│   ├── httpapi/          Chi routes, authentication and REST handlers
│   ├── queue/            Embedded browser interface
│   ├── mcp/              Streamable HTTP tools
│   ├── a2a/              Agent card and JSON-RPC handlers
│   ├── postgres/         Persistence and transactional outbox
│   └── jobs/             Signed webhook delivery and retries
├── migrations/           PostgreSQL schema migrations
├── Dockerfile
├── go.mod
├── go.sum
└── README.md
```

REST, MCP and A2A share one task service with the same permissions and state transitions.
