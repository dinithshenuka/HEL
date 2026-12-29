// Package a2a exposes HEL tasks through the Agent2Agent JSON-RPC binding.
package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/d15labs/hel/internal/tasks"
)

// New returns the public discovery card and the authenticated RPC endpoint.
func New(service *tasks.Service, baseURL string) (card, rpc http.Handler) {
	endpoint := strings.TrimRight(baseURL, "/") + "/a2a"
	info := &a2a.AgentCard{
		Name: "HEL", Version: "0.1.0",
		Description:          "Delegate a task or approval to a human. Use returnImmediately and poll GetTask for the result.",
		SupportedInterfaces:  []*a2a.AgentInterface{a2a.NewAgentInterface(endpoint, a2a.TransportProtocolJSONRPC)},
		DefaultInputModes:    []string{"text/plain", "application/json"},
		DefaultOutputModes:   []string{"application/json"},
		SecuritySchemes:      a2a.NamedSecuritySchemes{"bearer": a2a.HTTPAuthSecurityScheme{Scheme: "bearer"}},
		SecurityRequirements: a2a.SecurityRequirementsOptions{{"bearer": {}}},
		Skills: []a2a.AgentSkill{
			{ID: "task", Name: "Human task", Tags: []string{"human"}, Description: "Submit text instructions or a data part with title and description."},
			{ID: "approval", Name: "Human approval", Tags: []string{"approval"}, InputModes: []string{"application/json"}, Description: "Submit one data part with kind set to approval, a title and an optional description."},
		},
	}
	handler := &a2asrv.InterceptedHandler{Handler: &server{service: service}}
	return a2asrv.NewStaticAgentCardHandler(info), a2asrv.NewJSONRPCHandler(handler)
}

// Use the shared task service directly so human updates and other transports
// see the same durable state, including when HEL restarts between calls.
type server struct {
	service *tasks.Service
}

func (s *server) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	msg := req.Message
	if msg == nil || strings.TrimSpace(msg.ID) == "" || msg.Role != a2a.MessageRoleUser || len(msg.Parts) == 0 {
		return nil, a2a.ErrInvalidParams
	}
	if req.Config != nil && req.Config.PushConfig != nil {
		return nil, a2a.ErrPushNotificationNotSupported
	}
	actor := tasks.ActorFrom(ctx)
	var task tasks.Task
	var err error
	if msg.TaskID != "" {
		ref, parseErr := parseFundParts(msg.Parts)
		if parseErr != nil {
			return nil, parseErr
		}
		existing, getErr := s.service.Get(ctx, actor, string(msg.TaskID))
		if getErr != nil {
			return nil, protocolError(getErr)
		}
		if msg.ContextID != "" && msg.ContextID != existing.ContextID {
			return nil, a2a.ErrInvalidParams
		}
		task, err = s.service.Act(ctx, actor, string(msg.TaskID), "fund", tasks.ActionInput{PaymentRef: ref})
		if err != nil {
			return nil, protocolError(err)
		}
	} else {
		input, parseErr := parseParts(msg.Parts)
		if parseErr != nil {
			return nil, parseErr
		}
		if msg.ContextID != "" {
			if input.ContextID != "" && input.ContextID != msg.ContextID {
				return nil, a2a.ErrInvalidParams
			}
			input.ContextID = msg.ContextID
		}
		task, err = s.service.Create(ctx, actor, input, "a2a:"+msg.ID)
		if err != nil {
			return nil, protocolError(err)
		}
	}
	if (req.Config != nil && req.Config.ReturnImmediately) || task.Terminal() || task.Status == "quoted" {
		return toTask(task), nil
	}

	// A human response may take hours. Bound the HTTP wait and hand the
	// caller the durable task ID for subsequent polling.
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	timeout := time.NewTimer(25 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			return toTask(task), nil
		case <-poll.C:
			task, err = s.service.Get(ctx, actor, task.ID)
			if err != nil {
				return nil, protocolError(err)
			}
			if task.Terminal() || task.Status == "quoted" {
				return toTask(task), nil
			}
		}
	}
}

func parseParts(parts a2a.ContentParts) (tasks.CreateInput, error) {
	var input tasks.CreateInput
	if len(parts) == 1 && parts[0] != nil && parts[0].Data() != nil {
		raw, err := json.Marshal(parts[0].Data())
		if err != nil {
			return input, a2a.ErrInvalidParams
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			return input, a2a.ErrInvalidParams
		}
		return input, nil
	}
	var lines []string
	for _, part := range parts {
		if part == nil || part.Text() == "" {
			return input, a2a.ErrUnsupportedContentType
		}
		lines = append(lines, part.Text())
	}
	text := strings.TrimSpace(strings.Join(lines, "\n"))
	title, description, _ := strings.Cut(text, "\n")
	if runes := []rune(title); len(runes) > 200 {
		title, description = string(runes[:199])+"…", text
	}
	return tasks.CreateInput{Kind: "task", Title: title, Description: description}, nil
}

func parseFundParts(parts a2a.ContentParts) (string, error) {
	if len(parts) != 1 || parts[0] == nil || parts[0].Data() == nil {
		return "", a2a.ErrInvalidParams
	}
	raw, err := json.Marshal(parts[0].Data())
	if err != nil {
		return "", a2a.ErrInvalidParams
	}
	var payload struct {
		PaymentRef string `json:"payment_ref"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil || strings.TrimSpace(payload.PaymentRef) == "" {
		return "", a2a.ErrInvalidParams
	}
	return payload.PaymentRef, nil
}

func (s *server) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	if req.ID == "" {
		return nil, a2a.ErrInvalidParams
	}
	task, err := s.service.Get(ctx, tasks.ActorFrom(ctx), string(req.ID))
	if err != nil {
		return nil, protocolError(err)
	}
	return toTask(task), nil
}

func (s *server) CancelTask(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	if req.ID == "" {
		return nil, a2a.ErrInvalidParams
	}
	task, err := s.service.Act(ctx, tasks.ActorFrom(ctx), string(req.ID), "cancel", tasks.ActionInput{})
	if errors.Is(err, tasks.ErrConflict) {
		return nil, a2a.ErrTaskNotCancelable
	}
	if err != nil {
		return nil, protocolError(err)
	}
	return toTask(task), nil
}

func (s *server) ListTasks(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	if req.PageSize < 0 || req.PageSize > 100 {
		return nil, a2a.ErrInvalidParams
	}
	limit := req.PageSize
	if limit == 0 {
		limit = 50
	}
	offset := 0
	if req.PageToken != "" {
		n, err := strconv.Atoi(req.PageToken)
		if err != nil || n < 0 {
			return nil, a2a.ErrInvalidParams
		}
		offset = n
	}
	filter := tasks.Filter{Limit: limit, Offset: offset, ContextID: req.ContextID, After: req.StatusTimestampAfter}
	if req.Status != "" {
		filter.Statuses = []string{}
		for _, status := range []string{"pending", "assigned", "quoted", "funded", "in_progress", "approved", "completed", "rejected", "cancelled", "expired"} {
			if state(status) == req.Status {
				filter.Statuses = append(filter.Statuses, status)
			}
		}
	}
	items, err := s.service.List(ctx, tasks.ActorFrom(ctx), filter)
	if err != nil {
		return nil, protocolError(err)
	}
	page := &a2a.ListTasksResponse{PageSize: limit, TotalSize: items.Total, Tasks: []*a2a.Task{}}
	for _, item := range items.Tasks {
		task := toTask(item)
		if !req.IncludeArtifacts {
			task.Artifacts = nil
		}
		page.Tasks = append(page.Tasks, task)
	}
	if page.TotalSize-offset > limit {
		page.NextPageToken = strconv.Itoa(offset + limit)
	}
	return page, nil
}

func toTask(item tasks.Task) *a2a.Task {
	meta := map[string]any{"kind": item.Kind, "status": item.Status, "title": item.Title}
	if item.RequiresQuote {
		meta["requires_quote"] = true
	}
	if item.Quote != nil {
		meta["quote"] = item.Quote
	}
	if item.Payment != nil {
		meta["payment"] = item.Payment
	}
	task := &a2a.Task{
		ID: a2a.TaskID(item.ID), ContextID: item.ContextID,
		Status:   a2a.TaskStatus{State: state(item.Status), Timestamp: &item.UpdatedAt},
		Metadata: meta,
	}
	if item.Reason != "" {
		task.Status.Message = a2a.NewMessageForTask(a2a.MessageRoleAgent, task, a2a.NewTextPart(item.Reason))
		task.Status.Message.ID = item.ID + "-reason"
	}
	result := item.Result
	if item.Status == "approved" {
		result = map[string]any{"approved": true}
	}
	if result != nil {
		task.Artifacts = []*a2a.Artifact{{
			ID: a2a.ArtifactID(item.ID), Name: "result", Parts: a2a.ContentParts{a2a.NewDataPart(result)},
		}}
	}
	return task
}

func state(status string) a2a.TaskState {
	switch status {
	case "pending":
		return a2a.TaskStateSubmitted
	case "quoted":
		return a2a.TaskStateInputRequired
	case "assigned", "funded", "in_progress":
		return a2a.TaskStateWorking
	case "completed", "approved":
		return a2a.TaskStateCompleted
	case "rejected":
		return a2a.TaskStateRejected
	case "cancelled":
		return a2a.TaskStateCanceled
	default:
		return a2a.TaskStateFailed
	}
}

func protocolError(err error) error {
	switch {
	case errors.Is(err, tasks.ErrNotFound), errors.Is(err, tasks.ErrForbidden):
		return a2a.ErrTaskNotFound
	case errors.Is(err, tasks.ErrQuota), errors.Is(err, tasks.ErrInvalid), errors.Is(err, tasks.ErrConflict):
		return a2a.NewError(a2a.ErrInvalidParams, err.Error())
	default:
		return a2a.ErrInternalError
	}
}
