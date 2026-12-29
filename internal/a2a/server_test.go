package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/d15labs/hel/internal/tasks"
)

func TestJSONRPCWorkflow(t *testing.T) {
	service := tasks.New(tasks.NewMemoryStore())
	card, rpc := New(service, "https://hel.example/")
	response := httptest.NewRecorder()
	card.ServeHTTP(response, httptest.NewRequest("GET", "/.well-known/agent-card.json", nil))
	var info a2a.AgentCard
	if err := json.Unmarshal(response.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if len(info.SupportedInterfaces) != 1 || info.SupportedInterfaces[0].URL != "https://hel.example/a2a" || len(info.SecurityRequirements) == 0 {
		t.Fatalf("incorrect agent card %s", response.Body)
	}

	agent := tasks.Actor{ID: "bot", Role: "agent"}
	ctx := tasks.WithActor(t.Context(), agent)
	message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Check stock\nCount all items"))
	message.ContextID = "stocktake"
	req := a2a.SendMessageRequest{Message: message, Config: &a2a.SendMessageConfig{ReturnImmediately: true}}
	var sent struct{ Task a2a.Task }
	call(t, ctx, rpc, "SendMessage", req, &sent)
	id := sent.Task.ID
	if id == "" || sent.Task.Status.State != a2a.TaskStateSubmitted || sent.Task.ContextID != message.ContextID {
		t.Fatalf("unexpected response %+v", sent.Task)
	}
	call(t, ctx, rpc, "SendMessage", req, &sent)
	if sent.Task.ID != id {
		t.Fatalf("duplicate delivery created another task")
	}

	human := tasks.Actor{ID: "clerk", Role: "human"}
	for _, action := range []string{"claim", "start", "complete"} {
		var input tasks.ActionInput
		if action == "complete" {
			input.Result = map[string]any{"count": 10}
		}
		if _, err := service.Act(ctx, human, string(id), action, input); err != nil {
			t.Fatal(err)
		}
	}
	var task a2a.Task
	call(t, ctx, rpc, "GetTask", a2a.GetTaskRequest{ID: id}, &task)
	if task.Status.State != a2a.TaskStateCompleted || len(task.Artifacts) != 1 || len(task.Artifacts[0].Parts) != 1 {
		t.Fatalf("missing result %+v", task)
	}
	result := task.Artifacts[0].Parts[0].Data().(map[string]any)
	if result["count"] != float64(10) {
		t.Fatalf("wrong result %v", result)
	}
	var list a2a.ListTasksResponse
	call(t, ctx, rpc, "ListTasks", a2a.ListTasksRequest{ContextID: "stocktake"}, &list)
	if list.TotalSize != 1 || len(list.Tasks) != 1 || list.Tasks[0].ID != id || len(list.Tasks[0].Artifacts) != 0 {
		t.Fatalf("unexpected listing %+v", list)
	}

	req.Message = a2a.NewMessage(a2a.MessageRoleUser, a2a.NewDataPart(map[string]any{"title": "Restock?", "kind": "approval"}))
	call(t, ctx, rpc, "SendMessage", req, &sent)
	if sent.Task.Metadata["kind"] != "approval" {
		t.Fatalf("unexpected task kind %v", sent.Task.Metadata)
	}
	call(t, ctx, rpc, "CancelTask", a2a.CancelTaskRequest{ID: sent.Task.ID}, &task)
	if task.Status.State != a2a.TaskStateCanceled {
		t.Fatalf("expected cancellation, got %v", task.Status)
	}
}

func TestUnsupportedInputAndTaskIsolation(t *testing.T) {
	s := &server{service: tasks.New(tasks.NewMemoryStore())}
	actor := tasks.Actor{ID: "a", Role: "agent"}
	ctx := tasks.WithActor(t.Context(), actor)
	message := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewRawPart([]byte("file")))
	_, err := s.SendMessage(ctx, &a2a.SendMessageRequest{Message: message})
	if !errors.Is(err, a2a.ErrUnsupportedContentType) {
		t.Fatalf("unexpected error %v", err)
	}
	task, err := s.service.Create(ctx, actor, tasks.CreateInput{Title: "Read sensor"}, "")
	if err != nil {
		t.Fatal(err)
	}
	other := tasks.WithActor(t.Context(), tasks.Actor{ID: "b", Role: "agent"})
	_, err = s.CancelTask(other, &a2a.CancelTaskRequest{ID: a2a.TaskID(task.ID)})
	if !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("another agent could access task, got %v", err)
	}
}

func TestA2AQuotedTaskFundResume(t *testing.T) {
	service := tasks.New(tasks.NewMemoryStore())
	_, rpc := New(service, "https://hel.example")
	agent := tasks.Actor{ID: "ledger", Role: "agent"}
	human := tasks.Actor{ID: "alex", Role: "human"}
	ctx := tasks.WithActor(t.Context(), agent)

	var sent struct{ Task *a2a.Task }
	createReq := a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewDataPart(map[string]any{
			"title":          "Check showroom price",
			"requires_quote": true,
		})),
		Config: &a2a.SendMessageConfig{ReturnImmediately: true},
	}
	call(t, ctx, rpc, "SendMessage", createReq, &sent)
	id := sent.Task.ID

	if _, err := service.Act(ctx, human, string(id), "claim", tasks.ActionInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Act(ctx, human, string(id), "quote", tasks.ActionInput{
		Quote: &tasks.Quote{Amount: 2500, Currency: "LKR"},
	}); err != nil {
		t.Fatal(err)
	}

	var quoted a2a.Task
	call(t, ctx, rpc, "GetTask", a2a.GetTaskRequest{ID: id}, &quoted)
	if quoted.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("expected INPUT_REQUIRED for quoted task, got %v", quoted.Status.State)
	}

	resumeMsg := a2a.NewMessageForTask(a2a.MessageRoleUser, &quoted, a2a.NewDataPart(map[string]any{
		"payment_ref": "pay_a2a_1",
	}))
	var funded struct{ Task *a2a.Task }
	call(t, ctx, rpc, "SendMessage", a2a.SendMessageRequest{
		Message: resumeMsg,
		Config:  &a2a.SendMessageConfig{ReturnImmediately: true},
	}, &funded)
	if funded.Task.Status.State != a2a.TaskStateWorking || funded.Task.Metadata["status"] != "funded" {
		t.Fatalf("expected funded WORKING task, got %+v", funded.Task)
	}
}

func call(t *testing.T, ctx context.Context, rpc http.Handler, method string, params, result any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(ctx, "POST", "/a2a", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("A2A-Version", "1.0")
	response := httptest.NewRecorder()
	rpc.ServeHTTP(response, request)
	var envelope struct{ Result json.RawMessage }
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Result == nil {
		t.Fatalf("%s failed %s", method, response.Body)
	}
	if err := json.Unmarshal(envelope.Result, result); err != nil {
		t.Fatal(err)
	}
}
