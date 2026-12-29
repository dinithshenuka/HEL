package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/d15labs/hel/internal/tasks"
)

func TestAgentApprovalAcrossTransports(t *testing.T) {
	router := New(tasks.New(tasks.NewMemoryStore()), Config{
		BaseURL: "https://hel.example",
		Tokens: map[string]tasks.Actor{
			"client": {ID: "client", Role: "agent"},
			"other":  {ID: "other", Role: "agent"},
			"human":  {ID: "reviewer", Role: "human"},
			"second": {ID: "second", Role: "human"},
		},
	})
	call := func(method, path, token, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("A2A-Version", "1.0")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	call("GET", "/v1/tasks", "", "", 401)
	call("POST", "/v1/tasks", "human", `{"title":"test"}`, 403)
	call("POST", "/v1/tasks", "client", `{"title":"test","status":"approved"}`, 400)
	call("POST", "/mcp", "human", "{}", 403)
	call("POST", "/a2a", "human", "{}", 403)
	call("GET", "/demo.json", "", "", 404)

	tool := func(name, args string) tasks.Task {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
		raw := call("POST", "/mcp", "client", body, 200)
		var response struct {
			Result struct{ StructuredContent tasks.Task }
		}
		if err := json.Unmarshal([]byte(raw), &response); err != nil || response.Result.StructuredContent.ID == "" {
			t.Fatalf("invalid MCP response: %s", raw)
		}
		return response.Result.StructuredContent
	}
	approval := tool("create_task", `{"kind":"approval","title":"Publish release?"}`)
	path := "/v1/tasks/" + approval.ID
	call("GET", path, "other", "", 404)
	call("POST", path+"/claim", "client", "{}", 403)
	call("POST", path+"/approve", "human", "{}", 409)
	call("POST", path+"/claim", "human", "{}", 200)
	call("POST", path+"/approve", "second", "{}", 403)
	call("POST", path+"/approve", "human", "{}", 200)
	call("POST", path+"/cancel", "client", "{}", 409)
	result := tool("get_task", fmt.Sprintf(`{"id":%q}`, approval.ID))
	if result.Status != "approved" || len(result.Events) != 3 {
		t.Fatalf("bad approval: %+v", result)
	}
	a2a := call("POST", "/a2a", "client", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":%q}}`, approval.ID), 200)
	if !strings.Contains(a2a, `"TASK_STATE_COMPLETED"`) || !strings.Contains(a2a, `"approved":true`) {
		t.Fatal(a2a)
	}

	work := tool("create_task", `{"title":"Record ID"}`)
	path = "/v1/tasks/" + work.ID
	call("POST", path+"/claim", "human", "{}", 200)
	call("POST", path+"/start", "human", "{}", 200)
	call("POST", path+"/complete", "human", `{"result":{"id":9007199254740993}}`, 200)
	if got := call("GET", path, "client", "", 200); !strings.Contains(got, `"id":9007199254740993`) {
		t.Fatal(got)
	}
	if got := tool("get_task", fmt.Sprintf(`{"id":%q}`, work.ID)); got.Result["id"] != json.Number("9007199254740993") {
		t.Fatalf("MCP result: %v", got.Result)
	}
	call("GET", "/v1/tasks?limit=101", "client", "", 400)
	call("GET", "/v1/tasks?offset=-1", "client", "", 400)
	var page tasks.Page
	raw := call("GET", "/v1/tasks?limit=1&offset=1", "client", "", 200)
	if err := json.Unmarshal([]byte(raw), &page); err != nil || page.Total != 2 || len(page.Tasks) != 1 || page.Tasks[0].ID != approval.ID {
		t.Fatal(raw)
	}
}

func TestAdminDeleteTasks(t *testing.T) {
	svc := tasks.New(tasks.NewMemoryStore())
	router := New(svc, Config{
		BaseURL: "https://hel.example",
		Tokens: map[string]tasks.Actor{
			"agent": {ID: "bot", Role: "agent"},
			"human": {ID: "ann", Role: "human"},
			"admin": {ID: "root", Role: "admin"},
		},
	})
	call := func(method, path, token, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}

	first, err := svc.Create(t.Context(), tasks.Actor{ID: "bot", Role: "agent"}, tasks.CreateInput{Title: "First"}, "k1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Create(t.Context(), tasks.Actor{ID: "bot", Role: "agent"}, tasks.CreateInput{Title: "Second"}, "k2")
	if err != nil {
		t.Fatal(err)
	}

	call("DELETE", "/v1/admin/tasks/"+first.ID, "agent", "", 403)
	call("DELETE", "/v1/admin/tasks/"+first.ID, "human", "", 403)
	call("DELETE", "/v1/admin/tasks", "agent", "", 403)
	call("DELETE", "/v1/admin/tasks", "human", "", 403)

	call("GET", "/v1/tasks/"+first.ID, "admin", "", 200)
	call("DELETE", "/v1/admin/tasks/"+first.ID, "admin", "", 200)
	call("DELETE", "/v1/admin/tasks/"+first.ID, "admin", "", 404)
	call("GET", "/v1/tasks/"+first.ID, "admin", "", 404)

	// Remaining task is visible and wiped by DELETE /v1/admin/tasks.
	call("GET", "/v1/tasks/"+second.ID, "admin", "", 200)
	if got := call("DELETE", "/v1/admin/tasks", "admin", "", 200); !strings.Contains(got, `"deleted":1`) {
		t.Fatalf("unexpected delete-all response: %s", got)
	}
	var page tasks.Page
	raw := call("GET", "/v1/tasks", "admin", "", 200)
	if err := json.Unmarshal([]byte(raw), &page); err != nil || page.Total != 0 || len(page.Tasks) != 0 {
		t.Fatalf("expected empty queue after delete all: %s", raw)
	}
}

func TestPaidTaskHTTPAndMCP(t *testing.T) {
	router := New(tasks.New(tasks.NewMemoryStore()), Config{
		BaseURL: "https://hel.example",
		Tokens: map[string]tasks.Actor{
			"client": {ID: "client", Role: "agent"},
			"human":  {ID: "reviewer", Role: "human"},
		},
	})
	call := func(method, path, token, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	tool := func(name, args string) tasks.Task {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
		raw := call("POST", "/mcp", "client", body, 200)
		var response struct {
			Result struct{ StructuredContent tasks.Task }
		}
		if err := json.Unmarshal([]byte(raw), &response); err != nil || response.Result.StructuredContent.ID == "" {
			t.Fatalf("invalid MCP response: %s", raw)
		}
		return response.Result.StructuredContent
	}

	created := tool("create_task", `{"title":"Check showroom price","requires_quote":true,"requester":{"name":"Nilanthi Perera","phone":"+94770000000","can_contact_directly":true}}`)
	path := "/v1/tasks/" + created.ID
	call("POST", path+"/claim", "human", "{}", 200)
	call("POST", path+"/quote", "human", `{"quote":{"amount":2500,"currency":"LKR","notes":"Visit fee"}}`, 200)
	funded := tool("fund_task", fmt.Sprintf(`{"id":%q,"payment_ref":"pay_abc"}`, created.ID))
	if funded.Status != "funded" || funded.Payment == nil || funded.Payment.Status != "authorized" {
		t.Fatalf("unexpected funded task: %+v", funded)
	}
	call("POST", path+"/start", "human", "{}", 200)
	call("POST", path+"/cancel", "client", "{}", 409)
	done := call("POST", path+"/complete", "human", `{"result":{"model":"Yamaha FZ","price_lkr":985000}}`, 200)
	if !strings.Contains(done, `"status":"captured"`) {
		t.Fatalf("expected captured payment: %s", done)
	}
}
