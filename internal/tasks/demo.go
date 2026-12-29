package tasks

import (
	"context"
	"time"
)

// Demo creates a fresh local workspace using the normal lifecycle rules.
func Demo(ctx context.Context, human Actor) (*Service, error) {
	store := NewMemoryStore()
	service := New(store)
	now := service.now()
	examples := []struct {
		agent, kind, title, description string
		age, deadline                   time.Duration
		actions                         []string
	}{
		{"ledger", "approval", "Approve vendor payment", "Northstar Studio submitted invoice NS-1042 for $2,480 covering the May design sprint. The amount matches purchase order PO-381. Confirm whether the payment can be released.", 2 * time.Minute, 3 * time.Hour, nil},
		{"scout", "task", "Verify the delivery address", "The courier listed two entrances for 82 Market Street. Check the delivery notes and return the correct entrance and access hours.", 14 * time.Minute, 6 * time.Hour, nil},
		{"relay", "approval", "Review customer email", "A shipment is running two days late. Review the proposed response before it goes out.\n\n“We’ve rescheduled your delivery for Friday. We’ll refund the shipping fee to your original payment method.”", 32 * time.Minute, 0, nil},
		{"atlas", "task", "Check the launch checklist", "Verify that support coverage and the rollback owner are confirmed for the release. List any missing items.", time.Hour, 8 * time.Hour, []string{"claim", "start"}},
		{"scout", "task", "Compare supplier lead times", "Compare the current quotes from Bay Paper and Cedar Supply. Return the earliest delivery date and supplier name.", 2 * time.Hour, 0, nil},
		{"ledger", "approval", "Review a refund request", "Order #4812 was returned unopened within the 30-day window. Confirm the proposed $84 refund.", 3 * time.Hour, 24 * time.Hour, []string{"claim"}},
		{"atlas", "task", "Confirm training attendance", "Check the attendance sheet and report the number of participants.", 10 * time.Hour, 0, []string{"claim", "start", "complete"}},
		{"relay", "approval", "Approve the maintenance notice", "Review the scheduled maintenance window for the customer status page.", 24 * time.Hour, 0, []string{"claim", "approve"}},
	}
	for _, ex := range examples {
		at := now.Add(-ex.age)
		service.now = func() time.Time { return at }
		in := CreateInput{Kind: ex.kind, Title: ex.title, Description: ex.description}
		if ex.deadline > 0 {
			deadline := now.Add(ex.deadline)
			in.ExpiresAt = &deadline
		}
		t, err := service.Create(ctx, Actor{ID: ex.agent, Role: "agent"}, in, "")
		if err != nil {
			return nil, err
		}
		for _, action := range ex.actions {
			at = at.Add(5 * time.Minute)
			input := ActionInput{}
			if action == "complete" {
				input.Result = map[string]any{"participants": 18}
			}
			if _, err := service.Act(ctx, human, t.ID, action, input); err != nil {
				return nil, err
			}
		}
	}
	return New(store), nil
}
