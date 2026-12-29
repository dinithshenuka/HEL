// Package mcp exposes the agent side of HEL over Streamable HTTP.
package mcp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/d15labs/hel/internal/tasks"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type submission struct {
	Title         string           `json:"title" jsonschema:"Short instruction or decision to be made (1–200 characters)"`
	Description   string           `json:"description,omitempty" jsonschema:"Context and expected result for the human"`
	Kind          string           `json:"kind,omitempty" jsonschema:"task for a structured result or approval for a yes/no decision. Defaults to task."`
	ExpiresAt     string           `json:"expires_at,omitempty" jsonschema:"Optional RFC3339 deadline with timezone"`
	Key           string           `json:"idempotency_key,omitempty" jsonschema:"Reuse the same key when retrying a submission"`
	RequiresQuote bool             `json:"requires_quote,omitempty" jsonschema:"Require a human price quote and payment confirmation before work starts (task kind only)"`
	Requester     *tasks.Requester `json:"requester,omitempty" jsonschema:"Optional end-user contact info so the human can follow up directly if consented"`
}
type reference struct {
	ID string `json:"id" jsonschema:"HEL task ID"`
}
type funding struct {
	ID         string `json:"id" jsonschema:"HEL task ID"`
	PaymentRef string `json:"payment_ref" jsonschema:"Payment authorization or escrow reference from your payment provider"`
}

func New(s *tasks.Service) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "hel", Version: "0.1.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name: "create_task", Description: "Submit a task or approval to the human queue. Returns immediately with the task ID and status.",
		Annotations: &mcp.ToolAnnotations{Title: "Request human work", DestructiveHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in submission) (*mcp.CallToolResult, tasks.Task, error) {
		input := tasks.CreateInput{
			Title: in.Title, Description: in.Description, Kind: in.Kind,
			RequiresQuote: in.RequiresQuote, Requester: in.Requester,
		}
		if in.ExpiresAt != "" {
			at, err := time.Parse(time.RFC3339, in.ExpiresAt)
			if err != nil {
				return nil, tasks.Task{}, errors.New("expires_at must be an RFC3339 timestamp")
			}
			input.ExpiresAt = &at
		}
		return response(s.Create(ctx, tasks.ActorFrom(ctx), input, in.Key))
	})
	mcp.AddTool(server, &mcp.Tool{
		Name: "get_task", Description: "Read the current state, audit trail and human result of a task submitted by this agent.",
		Annotations: &mcp.ToolAnnotations{Title: "Get human task", ReadOnlyHint: true, DestructiveHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in reference) (*mcp.CallToolResult, tasks.Task, error) {
		return response(s.Get(ctx, tasks.ActorFrom(ctx), in.ID))
	})
	mcp.AddTool(server, &mcp.Tool{
		Name: "fund_task", Description: "Confirm payment authorization for a quoted task so the human operator can start work.",
		Annotations: &mcp.ToolAnnotations{Title: "Fund quoted task", DestructiveHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in funding) (*mcp.CallToolResult, tasks.Task, error) {
		return response(s.Act(ctx, tasks.ActorFrom(ctx), in.ID, "fund", tasks.ActionInput{PaymentRef: in.PaymentRef}))
	})
	mcp.AddTool(server, &mcp.Tool{
		Name: "cancel_task", Description: "Cancel an unfinished task submitted by this agent. A cancelled task cannot be resumed.",
		Annotations: &mcp.ToolAnnotations{Title: "Cancel human task", DestructiveHint: new(true)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in reference) (*mcp.CallToolResult, tasks.Task, error) {
		return response(s.Act(ctx, tasks.ActorFrom(ctx), in.ID, "cancel", tasks.ActionInput{}))
	})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 1 << 20,
	})
}

func response(t tasks.Task, err error) (*mcp.CallToolResult, tasks.Task, error) {
	if err != nil && !errors.Is(err, tasks.ErrQuota) && !errors.Is(err, tasks.ErrNotFound) && !errors.Is(err, tasks.ErrForbidden) && !errors.Is(err, tasks.ErrConflict) && !errors.Is(err, tasks.ErrInvalid) {
		slog.Error("MCP task operation failed", "error", err)
		err = errors.New("task service unavailable")
	}
	return nil, t, err
}
