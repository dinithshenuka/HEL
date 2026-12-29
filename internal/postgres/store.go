// Package postgres stores tasks, audit histories and pending webhook deliveries.
package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/d15labs/hel/internal/tasks"
	"github.com/d15labs/hel/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool        *pgxpool.Pool
	destination string
}

func Open(ctx context.Context, dsn string, destination string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := migrations.Apply(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	if destination != "" {
		destination = fmt.Sprintf("%x", sha256.Sum256([]byte(destination)))
	}
	return &Store{pool: pool, destination: destination}, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

func sessionHash(id string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
}

func (s *Store) SaveSession(ctx context.Context, id string, actor tasks.Actor, until time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM hel_sessions WHERE actor_id = $1 OR expires_at <= now()", actor.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO hel_sessions (id, actor_id, actor_role, expires_at) VALUES ($1, $2, $3, $4)", sessionHash(id), actor.ID, actor.Role, until)
		return err
	})
}

func (s *Store) GetSession(ctx context.Context, id string, now time.Time) (tasks.Actor, bool, error) {
	var actor tasks.Actor
	var until time.Time
	err := s.pool.QueryRow(ctx, "SELECT actor_id, actor_role, expires_at FROM hel_sessions WHERE id = $1", sessionHash(id)).Scan(&actor.ID, &actor.Role, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return tasks.Actor{}, false, nil
	}
	if err != nil {
		return tasks.Actor{}, false, err
	}
	if !now.Before(until) {
		_, _ = s.pool.Exec(ctx, "DELETE FROM hel_sessions WHERE id = $1", sessionHash(id))
		return tasks.Actor{}, false, nil
	}
	return actor, true, nil
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM hel_sessions WHERE id = $1", sessionHash(id))
	return err
}

func (s *Store) ClearSessions(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM hel_sessions")
	return err
}

func (s *Store) Insert(ctx context.Context, t tasks.Task, key, fingerprint string) (tasks.Task, error) {
	const insert = `INSERT INTO hel_tasks
		(id, creator, idempotency_key, fingerprint, created_at, due_at, version, payload)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8)
		ON CONFLICT DO NOTHING`
	var inserted bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Serialize quota checks per creator across replicas.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 1))", t.CreatedBy); err != nil {
			return err
		}
		var full bool
		if err := tx.QueryRow(ctx, `SELECT count(*) >= $2 FROM hel_tasks WHERE creator=$1 AND status IN ('pending','assigned','quoted','funded','in_progress') AND (due_at IS NULL OR due_at > $3)`, t.CreatedBy, tasks.MaxOpen, t.CreatedAt).Scan(&full); err != nil {
			return err
		}
		if full {
			return tasks.ErrQuota
		}
		tag, err := tx.Exec(ctx, insert, t.ID, t.CreatedBy, key, fingerprint, t.CreatedAt, t.ExpiresAt, t.Version, t)
		inserted = tag.RowsAffected() == 1
		return err
	})
	if errors.Is(err, tasks.ErrQuota) && key != "" {
		existing, replayErr := s.Replay(ctx, t.CreatedBy, key, fingerprint)
		if !errors.Is(replayErr, tasks.ErrNotFound) {
			return existing, replayErr
		}
	}
	if err != nil {
		return tasks.Task{}, err
	}
	if inserted {
		return t, nil
	}
	// A separate statement sees the winning transaction even after a concurrent insert.
	return s.Replay(ctx, t.CreatedBy, key, fingerprint)
}

func (s *Store) Replay(ctx context.Context, creator, key, fingerprint string) (tasks.Task, error) {
	var existing tasks.Task
	var saved string
	err := s.pool.QueryRow(ctx, `SELECT payload,fingerprint FROM hel_tasks WHERE creator=$1 AND idempotency_key=$2`, creator, key).Scan(&existing, &saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return tasks.Task{}, tasks.ErrNotFound
	}
	if err == nil && saved != fingerprint {
		return tasks.Task{}, tasks.ErrConflict
	}
	return existing, err
}

func (s *Store) Get(ctx context.Context, id string) (tasks.Task, error) {
	var task tasks.Task
	err := s.pool.QueryRow(ctx, "SELECT payload FROM hel_tasks WHERE id = $1", id).Scan(&task)
	if errors.Is(err, pgx.ErrNoRows) {
		return tasks.Task{}, tasks.ErrNotFound
	}
	return task, err
}

func (s *Store) List(ctx context.Context, creator string, f tasks.Filter, now time.Time) (tasks.Page, error) {
	// Apply deadlines before filtering so unswept tasks appear on the correct page.
	const where = ` FROM hel_tasks WHERE ($1::text='' OR creator=$1)
 AND ($2::text='' OR context_id=$2)
 AND ($3::text[] IS NULL OR (CASE WHEN due_at <= $4 THEN 'expired' ELSE status END)=ANY($3))
 AND ($5::timestamptz IS NULL OR (CASE WHEN due_at <= $4 THEN $4 ELSE (payload->>'updated_at')::timestamptz END)>$5)
 AND ($6::text='' OR kind=$6)
 AND ($7::text='' OR assignee=$7)
 AND ($8::text='' OR position(lower($8) in lower(concat_ws(' ', payload->>'title', id, creator, assignee, COALESCE(payload->>'description',''), COALESCE(payload->'requester'->>'name',''), COALESCE(payload->'requester'->>'email',''), COALESCE(payload->'requester'->>'phone',''))))>0)`
	args := []any{creator, f.ContextID, f.Statuses, now, f.After, f.Kind, f.Assignee, f.Query}
	var page tasks.Page
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT count(*)"+where, args...).Scan(&page.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT payload"+where+" ORDER BY created_at DESC,id DESC LIMIT $9 OFFSET $10", append(args, f.Limit, f.Offset)...)
		if err != nil {
			return err
		}
		page.Tasks, err = pgx.CollectRows(rows, pgx.RowTo[tasks.Task])
		return err
	})
	return page, err
}

func (s *Store) Due(ctx context.Context, now time.Time) ([]tasks.Task, error) {
	rows, err := s.pool.Query(ctx, "SELECT payload FROM hel_tasks WHERE due_at <= $1 ORDER BY due_at LIMIT 100", now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[tasks.Task])
}

func (s *Store) Update(ctx context.Context, t tasks.Task, previousVersion int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		due := t.EffectiveDeadline()
		const update = `UPDATE hel_tasks SET payload = $1, version = $2, due_at = $3
			WHERE id = $4 AND version = $5`
		tag, err := tx.Exec(ctx, update, t, t.Version, due, t.ID, previousVersion)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM hel_tasks WHERE id = $1)", t.ID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return tasks.ErrNotFound
			}
			return tasks.ErrConflict
		}
		if s.destination != "" && t.Terminal() {
			_, err = tx.Exec(ctx, "INSERT INTO hel_webhooks (task_id, available_at,destination) VALUES ($1, $2,$3)", t.ID, t.UpdatedAt, s.destination)
		}
		return err
	})
}

func (s *Store) Delete(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM hel_webhooks WHERE task_id = $1", id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM hel_tasks WHERE id = $1", id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return tasks.ErrNotFound
		}
		return nil
	})
}

func (s *Store) DeleteAll(ctx context.Context) (int, error) {
	var deleted int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM hel_webhooks"); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM hel_tasks")
		if err != nil {
			return err
		}
		deleted = int(tag.RowsAffected())
		return nil
	})
	return deleted, err
}

// Purge only old delivery metadata. The task and its audit history remain.
func (s *Store) PurgeDeliveries(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM hel_webhooks WHERE task_id IN (
 SELECT task_id FROM hel_webhooks WHERE created_at < now() - interval '30 days'
 ORDER BY created_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}

func (s *Store) NextDelivery(ctx context.Context, now time.Time) (*tasks.Delivery, error) {
	// Claim and read in one statement. A crashed worker's lease expires automatically.
	const claim = `WITH candidate AS (
			SELECT task_id FROM hel_webhooks WHERE available_at <= $1 AND destination=$3 AND attempt<12 AND created_at > $1::timestamptz - interval '7 days'
			ORDER BY available_at, task_id LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE hel_webhooks AS w SET attempt = w.attempt + 1, available_at = $2
		FROM candidate c JOIN hel_tasks t ON t.id = c.task_id
		WHERE w.task_id = c.task_id RETURNING t.payload, w.attempt`
	var delivery tasks.Delivery
	err := s.pool.QueryRow(ctx, claim, now, now.Add(time.Minute), s.destination).Scan(&delivery.Task, &delivery.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &delivery, nil
}

func (s *Store) FinishDelivery(ctx context.Context, id string, attempt int, retryAt *time.Time) error {
	query := "DELETE FROM hel_webhooks WHERE task_id = $1 AND attempt = $2"
	args := []any{id, attempt}
	if retryAt != nil {
		query = "UPDATE hel_webhooks SET available_at = $3 WHERE task_id = $1 AND attempt = $2"
		args = append(args, *retryAt)
	}
	tag, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return tasks.ErrConflict
	}
	return nil
}
