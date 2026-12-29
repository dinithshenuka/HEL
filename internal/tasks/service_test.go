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

func TestPaidTaskLifecycleAndEdgeCases(t *testing.T) {
	ctx := t.Context()
	s := New(NewMemoryStore())
	now := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	agent := Actor{ID: "agent", Role: "agent"}
	human := Actor{ID: "alex", Role: "human"}

	// Approvals cannot require quotes.
	if _, err := s.Create(ctx, agent, CreateInput{Title: "Bad", Kind: "approval", RequiresQuote: true}, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("approval with quote: %v", err)
	}

	req := &Requester{Name: "Nilanthi Perera", Phone: "+94771234567", CanContactDirectly: true}
	task, err := s.Create(ctx, agent, CreateInput{
		Title:         "Check bike prices at showroom",
		RequiresQuote: true,
		Requester:     req,
	}, "paid-1")
	if err != nil {
		t.Fatal(err)
	}
	if task.Requester == nil || task.Requester.Name != "Nilanthi Perera" || !task.Requester.CanContactDirectly {
		t.Fatalf("missing requester: %+v", task.Requester)
	}

	// Claim -> cannot start before quote & funding.
	if _, err := s.Act(ctx, human, task.ID, "claim", ActionInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, human, task.ID, "start", ActionInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("started unfunded paid task: %v", err)
	}

	// Unclaim returns task to pending.
	unclaimed, err := s.Act(ctx, human, task.ID, "unclaim", ActionInput{})
	if err != nil || unclaimed.Status != "pending" || unclaimed.Assignee != "" {
		t.Fatalf("unclaim: %+v %v", unclaimed, err)
	}

	// Re-claim and quote.
	if _, err := s.Act(ctx, human, task.ID, "claim", ActionInput{}); err != nil {
		t.Fatal(err)
	}
	validUntil := now.Add(2 * time.Hour)
	quoted, err := s.Act(ctx, human, task.ID, "quote", ActionInput{
		Quote: &Quote{Amount: 2500, Currency: "lkr", Notes: "Showroom visit", ValidUntil: &validUntil},
	})
	if err != nil || quoted.Status != "quoted" || quoted.Quote.Currency != "LKR" {
		t.Fatalf("quote: %+v %v", quoted, err)
	}

	// Human cannot fund; agent funds.
	if _, err := s.Act(ctx, human, task.ID, "fund", ActionInput{PaymentRef: "pay_123"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("human funded: %v", err)
	}
	funded, err := s.Act(ctx, agent, task.ID, "fund", ActionInput{PaymentRef: "pay_123"})
	if err != nil || funded.Status != "funded" || funded.Payment == nil || funded.Payment.Status != "authorized" {
		t.Fatalf("fund: %+v %v", funded, err)
	}
	// Idempotent retry with same payment_ref succeeds without bumping version; different ref conflicts.
	retry, err := s.Act(ctx, agent, task.ID, "fund", ActionInput{PaymentRef: "pay_123"})
	if err != nil || retry.Version != funded.Version || retry.Status != "funded" {
		t.Fatalf("idempotent fund retry: %+v %v", retry, err)
	}
	if _, err := s.Act(ctx, agent, task.ID, "fund", ActionInput{PaymentRef: "pay_other"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting fund retry: %v", err)
	}

	// Cannot unclaim once funded.
	if _, err := s.Act(ctx, human, task.ID, "unclaim", ActionInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("unclaimed funded task: %v", err)
	}

	// Start -> agent cannot cancel mid-work on paid task.
	if _, err := s.Act(ctx, human, task.ID, "start", ActionInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, agent, task.ID, "cancel", ActionInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("cancelled in-progress paid task: %v", err)
	}

	// Complete -> captures payment.
	done, err := s.Act(ctx, human, task.ID, "complete", ActionInput{Result: map[string]any{"price_lkr": 985000}})
	if err != nil || done.Status != "completed" || done.Payment.Status != "captured" {
		t.Fatalf("complete: %+v %v", done, err)
	}
}

func TestQuoteExpiryAndPaymentRelease(t *testing.T) {
	ctx := t.Context()
	s := New(NewMemoryStore())
	now := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	agent := Actor{ID: "agent", Role: "agent"}
	human := Actor{ID: "alex", Role: "human"}

	// Case 1: Quote expires before funding.
	t1, err := s.Create(ctx, agent, CreateInput{Title: "Expiring quote", RequiresQuote: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, human, t1.ID, "claim", ActionInput{}); err != nil {
		t.Fatal(err)
	}
	qExpiry := now.Add(time.Hour)
	if _, err := s.Act(ctx, human, t1.ID, "quote", ActionInput{Quote: &Quote{Amount: 1000, Currency: "USD", ValidUntil: &qExpiry}}); err != nil {
		t.Fatal(err)
	}
	now = qExpiry
	if _, err := s.Act(ctx, agent, t1.ID, "fund", ActionInput{PaymentRef: "late"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("funded expired quote: %v", err)
	}
	got, err := s.Get(ctx, agent, t1.ID)
	if err != nil || got.Status != "expired" {
		t.Fatalf("expected expired quote task: %+v %v", got, err)
	}

	// Case 2: Cancel a funded task releases payment hold.
	t2, err := s.Create(ctx, agent, CreateInput{Title: "Cancel before start", RequiresQuote: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Act(ctx, human, t2.ID, "claim", ActionInput{})
	_, _ = s.Act(ctx, human, t2.ID, "quote", ActionInput{Quote: &Quote{Amount: 50, Currency: "USD"}})
	_, _ = s.Act(ctx, agent, t2.ID, "fund", ActionInput{PaymentRef: "hold_1"})
	cancelled, err := s.Act(ctx, agent, t2.ID, "cancel", ActionInput{})
	if err != nil || cancelled.Status != "cancelled" || cancelled.Payment.Status != "released" {
		t.Fatalf("cancel funded: %+v %v", cancelled, err)
	}

	// Case 3: Reject an in-progress paid task releases payment hold.
	t3, err := s.Create(ctx, agent, CreateInput{Title: "Reject in progress", RequiresQuote: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Act(ctx, human, t3.ID, "claim", ActionInput{})
	_, _ = s.Act(ctx, human, t3.ID, "quote", ActionInput{Quote: &Quote{Amount: 50, Currency: "USD"}})
	_, _ = s.Act(ctx, agent, t3.ID, "fund", ActionInput{PaymentRef: "hold_2"})
	_, _ = s.Act(ctx, human, t3.ID, "start", ActionInput{})
	rejected, err := s.Act(ctx, human, t3.ID, "reject", ActionInput{Reason: "Showroom closed permanently"})
	if err != nil || rejected.Status != "rejected" || rejected.Payment.Status != "released" {
		t.Fatalf("reject funded: %+v %v", rejected, err)
	}
}
