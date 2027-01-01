package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testConfig(api, _ string) Config {
	return Config{APIURL: api}
}

func TestConfigRejectsUnsafeSettings(t *testing.T) {
	c := testConfig("http://runner-api:8080", "")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	tests := []func(*Config){func(c *Config) { c.APIURL = "http://u:p@api" }, func(c *Config) { c.APIURL = "" }}
	for i, change := range tests {
		bad := c
		change(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestMCPTaskWorkflow(t *testing.T) {
	var mu sync.Mutex
	var messages []map[string]any
	var creates int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/conversations":
			creates++
			var body struct {
				Repository repository `json:"repository"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(conversation{ID: "conv-1", Repository: &body.Repository})
		case r.Method == "GET" && r.URL.Path == "/v1/conversations":
			fmt.Fprint(w, `{"conversations":[{"id":"conv-1"},{"id":"other"}]}`)
		case r.Method == "GET" && (r.URL.Path == "/v1/conversations/conv-1" || r.URL.Path == "/v1/conversations/other"):
			repo := "https://github.com/example/allowed.git"
			if strings.HasSuffix(r.URL.Path, "other") {
				repo = "https://github.com/example/private.git"
			}
			_ = json.NewEncoder(w).Encode(conversation{ID: strings.TrimPrefix(r.URL.Path, "/v1/conversations/"), Repository: &repository{URL: repo, Revision: "main"}})
		case r.Method == "POST" && (r.URL.Path == "/v1/conversations/conv-1/messages" || r.URL.Path == "/v1/conversations/other/messages"):
			var msg map[string]any
			_ = json.NewDecoder(r.Body).Decode(&msg)
			messages = append(messages, msg)
			w.WriteHeader(202)
			fmt.Fprint(w, `{"message":{"status":"queued"},"queued":true}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/messages"):
			fmt.Fprint(w, `{"messages":[{"role":"assistant","content":"done"}]}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/runs/active"):
			fmt.Fprint(w, `{"runs":[]}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/approvals"):
			fmt.Fprint(w, `{"approvals":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	c := testConfig(api.URL, "")
	handler, err := NewHandler(c)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 4 {
		t.Fatalf("list tools: %#v %v", tools, err)
	}
	for _, tool := range tools.Tools {
		schemes, _ := json.Marshal(tool.Meta["securitySchemes"])
		if !strings.Contains(string(schemes), `"type":"noauth"`) {
			t.Fatalf("tool %s has incorrect security schemes: %s", tool.Name, schemes)
		}
		if tool.Name == "start_task" {
			schema, _ := json.Marshal(tool.InputSchema)
			if !strings.Contains(string(schema), `"context"`) {
				t.Fatalf("start_task schema missing context: %s", schema)
			}
		}
	}
	call := func(name string, args any) *mcp.CallToolResult {
		t.Helper()
		result, e := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		if e != nil {
			t.Fatal(e)
		}
		if result.IsError {
			t.Fatalf("%s: %#v", name, result)
		}
		return result
	}
	start := call("start_task", map[string]any{"repository_url": "https://github.com/example/allowed.git", "revision": "main", "prompt": "fix it", "request_id": "request-1"})
	encoded, _ := json.Marshal(start.StructuredContent)
	if !strings.Contains(string(encoded), "conv-1") {
		t.Fatalf("start result: %s", encoded)
	}
	call("send_message", map[string]any{"conversation_id": "conv-1", "prompt": "add tests", "request_id": "request-2"})
	status := call("get_task", map[string]any{"conversation_id": "conv-1"})
	encoded, _ = json.Marshal(status.StructuredContent)
	if !strings.Contains(string(encoded), "done") || !strings.Contains(string(encoded), "approvals") {
		t.Fatalf("status: %s", encoded)
	}
	listing := call("list_tasks", map[string]any{})
	encoded, _ = json.Marshal(listing.StructuredContent)
	if !strings.Contains(string(encoded), "conv-1") || !strings.Contains(string(encoded), "other") {
		t.Fatalf("list: %s", encoded)
	}
	call("send_message", map[string]any{"conversation_id": "other", "prompt": "work on other repo", "request_id": "request-3"})
	call("start_task", map[string]any{"repository_url": "https://github.com/example/allowed.git", "revision": "main", "prompt": "fix it", "context": "Earlier discussion:\nKeep the API compatible.", "request_id": "request-4"})
	mu.Lock()
	defer mu.Unlock()
	if creates != 2 || len(messages) != 4 || messages[0]["clientMessageId"] != "request-1" || messages[1]["clientMessageId"] != "request-2" || messages[2]["clientMessageId"] != "request-3" || messages[3]["clientMessageId"] != "request-4" {
		t.Fatalf("API calls: creates=%d messages=%#v", creates, messages)
	}
	if messages[0]["content"] != "fix it" || messages[3]["content"] != "Context:\nEarlier discussion:\nKeep the API compatible.\n\nTask:\nfix it" {
		t.Fatalf("unexpected task content: %#v", messages)
	}
}

func TestStartPartialFailureCanResumeSameConversation(t *testing.T) {
	var creates, sends int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/conversations":
			creates++
			fmt.Fprint(w, `{"id":"conv-1"}`)
		case r.Method == "GET" && r.URL.Path == "/v1/conversations/conv-1":
			fmt.Fprint(w, `{"id":"conv-1","repository":{"url":"https://github.com/example/allowed.git","revision":"main"}}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/messages"):
			sends++
			var msg map[string]string
			_ = json.NewDecoder(r.Body).Decode(&msg)
			if msg["clientMessageId"] != "retry-1" {
				t.Errorf("wrong retry ID: %v", msg)
			}
			if msg["content"] != "Context:\nPrevious discussion\n\nTask:\nwork" {
				t.Errorf("wrong retry content: %v", msg)
			}
			if sends == 1 {
				http.Error(w, "temporary error", http.StatusBadGateway)
				return
			}
			fmt.Fprint(w, `{"message":{"status":"running"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	c := testConfig(api.URL, "https://id.example/introspect")
	a := newAPI(c)
	in := startInput{RepositoryURL: "https://github.com/example/allowed.git", Revision: "main", Prompt: "work", Context: "Previous discussion", RequestID: "retry-1"}
	first, err := a.start(context.Background(), in)
	if err != nil || first.ConversationID != "conv-1" || first.Warning == "" {
		t.Fatalf("partial: %#v %v", first, err)
	}
	in.ConversationID = first.ConversationID
	second, err := a.start(context.Background(), in)
	if err != nil || second.Warning != "" || creates != 1 || sends != 2 {
		t.Fatalf("retry: %#v %v creates=%d sends=%d", second, err, creates, sends)
	}
	in.RepositoryURL = "https://github.com/other/repo"
	if _, err := a.start(context.Background(), in); err == nil || creates != 1 {
		t.Fatal("retry accepted mismatched repository")
	}
}

func TestStartRejectsOversizedContextBeforeCreatingConversation(t *testing.T) {
	called := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer api.Close()
	a := newAPI(testConfig(api.URL, ""))
	_, err := a.start(context.Background(), startInput{Prompt: "work", Context: strings.Repeat("x", 100000), RequestID: "request-1"})
	if err == nil || called {
		t.Fatalf("expected validation error before API request, got err=%v called=%v", err, called)
	}
}
