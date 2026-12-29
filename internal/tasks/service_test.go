package tasks

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentClaims(t *testing.T) {
	ctx := t.Context()
	s := New(NewMemoryStore())
	agent := Actor{ID: "agent", Role: "agent"}
	task, err := s.Create(ctx, agent, CreateInput{Title: "Check stock"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var group sync.WaitGroup
	for i := range 20 {
		group.Go(func() {
			actor := Actor{ID: strconv.Itoa(i), Role: "human"}
			_, err := s.Act(ctx, actor, task.ID, "claim", ActionInput{})
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrConflict) {
				t.Error(err)
			}
		})
	}
	group.Wait()
	got, err := s.Get(ctx, agent, task.ID)
	if err != nil || wins.Load() != 1 || got.Version != 2 || got.Assignee == "" || len(got.Events) != 2 {
		t.Fatalf("%d claims: %+v, %v", wins.Load(), got, err)
	}
}

func TestDeadlineAndRetries(t *testing.T) {
	ctx := t.Context()
	s := New(NewMemoryStore())
	now := time.Now()
	s.now = func() time.Time { return now }
	agent := Actor{ID: "agent", Role: "agent"}
	deadline := now.Add(time.Hour)
	in := CreateInput{Title: "Check stock", ExpiresAt: &deadline}
	first, err := s.Create(ctx, agent, in, "key")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.Create(ctx, agent, in, "key")
	if err != nil || replay.ID != first.ID {
		t.Fatalf("retry: %v, %v", replay, err)
	}
	in.Title = "Another task"
	if _, err := s.Create(ctx, agent, in, "key"); !errors.Is(err, ErrConflict) {
		t.Fatalf("key reuse: %v", err)
	}
	now = deadline
	if _, err := s.Create(ctx, agent, in, "key"); !errors.Is(err, ErrConflict) {
		t.Fatalf("late key conflict: %v", err)
	}
	in.Title = "Check stock"
	if _, err := s.Create(ctx, agent, in, "unused"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("late creation: %v", err)
	}
	replay, err = s.Create(ctx, agent, in, "key")
	if err != nil || replay.ID != first.ID || replay.Status != "expired" {
		t.Fatalf("late replay: %+v %v", replay, err)
	}
	if _, err := s.Act(ctx, agent, first.ID, "cancel", ActionInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("late cancel: %v", err)
	}
	if err := s.ExpireDue(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, agent, first.ID)
	if err != nil || got.Status != "expired" || len(got.Events) != 2 {
		t.Fatalf("expiry: %+v, %v", got, err)
	}
}

func TestRejection(t *testing.T) {
	ctx := t.Context()
	s := New(NewMemoryStore())
	agent := Actor{ID: "agent", Role: "agent"}
	human := Actor{ID: "human", Role: "human"}
	task, err := s.Create(ctx, agent, CreateInput{Title: "Check stock"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, human, task.ID, "claim", ActionInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, human, task.ID, "approve", ActionInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approved ordinary task: %v", err)
	}
	if _, err := s.Act(ctx, human, task.ID, "reject", ActionInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("rejected without reason: %v", err)
	}
	got, err := s.Act(ctx, human, task.ID, "reject", ActionInput{Reason: "Missing item ID"})
	if err != nil || got.Status != "rejected" || got.Reason != "Missing item ID" {
		t.Fatalf("rejection: %+v, %v", got, err)
	}
}

func TestOpenQuota(t *testing.T) {
	s := New(NewMemoryStore())
	ctx := t.Context()
	agent := Actor{ID: "agent", Role: "agent"}
	input := CreateInput{Title: "Item"}
	for i := range MaxOpen {
		if _, err := s.Create(ctx, agent, input, strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create(ctx, agent, input, "extra"); !errors.Is(err, ErrQuota) {
		t.Fatal(err)
	}
	task, err := s.Create(ctx, agent, input, "0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, agent, task.ID, "cancel", ActionInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, agent, input, "extra"); err != nil {
		t.Fatal(err)
	}
}
