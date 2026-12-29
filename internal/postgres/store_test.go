package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/d15labs/hel/internal/tasks"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestTaskPersistence(t *testing.T) {
	dsn := os.Getenv("HEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HEL_TEST_DATABASE_URL to run with PostgreSQL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	schema := "hel_" + uuid.NewString()
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE")
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("HEL_TEST_DATABASE_URL must be a PostgreSQL URL")
	}
	query := u.Query()
	query.Set("search_path", quoted)
	u.RawQuery = query.Encode()
	open := func() *Store {
		store, err := Open(ctx, u.String(), "https://example.test/hook")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.Close)
		return store
	}
	s := open()
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(time.Hour)
	task := tasks.Task{
		ID: "first", CreatedBy: "agent", CreatedAt: now, UpdatedAt: now,
		ExpiresAt: &deadline, Status: "pending", Kind: "task", Version: 1,
	}
	if _, err := s.Insert(ctx, task, "key", "body"); err != nil {
		t.Fatal(err)
	}
	other := task
	other.ID, other.CreatedBy, other.CreatedAt = "second", "other", now.Add(time.Minute)
	other.ExpiresAt = nil
	if _, err := s.Insert(ctx, other, "key", "body"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.List(ctx, "", tasks.Filter{Limit: 100}, now); err != nil || len(list.Tasks) != 2 || list.Tasks[0].ID != other.ID {
		t.Fatalf("list all = %v, %v", list, err)
	}
	if list, err := s.List(ctx, "agent", tasks.Filter{Limit: 100}, now); err != nil || len(list.Tasks) != 1 || list.Tasks[0].ID != task.ID {
		t.Fatalf("scoped list = %v, %v", list, err)
	}
	if page, err := s.List(ctx, "", tasks.Filter{Limit: 1, Statuses: []string{"expired"}}, deadline); err != nil || page.Total != 1 || len(page.Tasks) != 1 || page.Tasks[0].ID != task.ID {
		t.Fatalf("deadline filter: %+v %v", page, err)
	}
	if due, err := s.Due(ctx, deadline); err != nil || len(due) != 1 || due[0].ID != task.ID {
		t.Fatalf("due = %v, %v", due, err)
	}
	if _, err := s.Get(ctx, "unknown"); !errors.Is(err, tasks.ErrNotFound) {
		t.Fatalf("unknown task = %v", err)
	}

	task.Status, task.Version = "completed", 2
	task.Result = map[string]any{"text": "done", "id": json.Number("9007199254740993")}
	if err := s.Update(ctx, task, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, task, 1); !errors.Is(err, tasks.ErrConflict) {
		t.Fatalf("stale update = %v", err)
	}
	if due, err := s.Due(ctx, deadline); err != nil || len(due) != 0 {
		t.Fatalf("terminal tasks still due = %v, %v", due, err)
	}
	s = open() // A fresh instance must observe the same task and durable delivery.
	retry := tasks.Task{ID: "retry", CreatedBy: task.CreatedBy, CreatedAt: now, Version: 1}
	if got, err := s.Insert(ctx, retry, "key", "body"); err != nil || got.ID != task.ID || got.Result["text"] != "done" || got.Result["id"] != json.Number("9007199254740993") {
		t.Fatalf("idempotent retry = %v, %v", got, err)
	}
	if _, err := s.Insert(ctx, retry, "key", "different"); !errors.Is(err, tasks.ErrConflict) {
		t.Fatalf("changed request = %v", err)
	}

	checkAttempt := func(at time.Time, want int) {
		t.Helper()
		d, err := s.NextDelivery(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		if want == 0 && d == nil {
			return
		}
		if d == nil || d.Task.ID != task.ID || d.Attempt != want {
			t.Fatalf("expected attempt %d, got %v", want, d)
		}
	}
	// A different receiver must never inherit queued task data.
	otherStore, err := Open(ctx, u.String(), "https://new.example.test/hook")
	if err != nil {
		t.Fatal(err)
	}
	defer otherStore.Close()
	if d, err := otherStore.NextDelivery(ctx, now); err != nil || d != nil {
		t.Fatalf("destination changed: %v %v", d, err)
	}
	if d, err := s.NextDelivery(ctx, now.Add(8*24*time.Hour)); err != nil || d != nil {
		t.Fatalf("too old: %v %v", d, err)
	}
	checkAttempt(now, 1)
	checkAttempt(now, 0)
	checkAttempt(now.Add(time.Minute), 2)
	if err := s.FinishDelivery(ctx, task.ID, 1, nil); !errors.Is(err, tasks.ErrConflict) {
		t.Fatalf("stale acknowledgement = %v", err)
	}
	if err := s.FinishDelivery(ctx, task.ID, 2, &deadline); err != nil {
		t.Fatal(err)
	}
	checkAttempt(now.Add(2*time.Minute), 0)
	checkAttempt(deadline, 3)
	if err := s.FinishDelivery(ctx, task.ID, 3, nil); err != nil {
		t.Fatal(err)
	}
	checkAttempt(deadline.Add(time.Hour), 0)

	service := tasks.New(s)
	actor := tasks.Actor{ID: "limited", Role: "agent"}
	input := tasks.CreateInput{Title: "quota"}
	for i := range tasks.MaxOpen {
		if _, err := service.Create(ctx, actor, input, strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.Create(ctx, actor, input, "new"); !errors.Is(err, tasks.ErrQuota) {
		t.Fatal(err)
	}
	if _, err := service.Create(ctx, actor, input, "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO hel_webhooks(task_id,available_at,attempt,destination)
 VALUES ('first',now(),12,$1)`, s.destination); err != nil {
		t.Fatal(err)
	}
	checkAttempt(now.Add(time.Hour), 0)
	if _, err := s.pool.Exec(ctx, `UPDATE hel_webhooks SET created_at=now()-interval '31 days'`); err != nil {
		t.Fatal(err)
	}
	if err := s.PurgeDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM hel_webhooks").Scan(&count); err != nil || count != 0 {
		t.Fatalf("purge %d %v", count, err)
	}
}
