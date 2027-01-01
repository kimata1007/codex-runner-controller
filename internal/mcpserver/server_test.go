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
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testConfig(api, intro string) Config {
	return Config{APIURL: api, ResourceURL: "https://runner.example/mcp", IssuerURL: "https://id.example", IntrospectionURL: intro, IntrospectionClientID: "client", IntrospectionClientSecret: "secret", AllowedSubject: "alice", AllowedRepositories: []string{"https://github.com/example/allowed.git"}}
}

func TestConfigRejectsUnsafeSettings(t *testing.T) {
	c := testConfig("http://runner-api:8080", "https://id.example/introspect")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	tests := []func(*Config){func(c *Config) { c.ResourceURL = "http://example/mcp" }, func(c *Config) { c.IssuerURL = "http://example" }, func(c *Config) { c.IntrospectionURL = "http://example" }, func(c *Config) { c.AllowedSubject = "" }, func(c *Config) { c.AllowedRepositories = nil }, func(c *Config) { c.AllowedRepositories = []string{"https://user:pass@example/repo"} }, func(c *Config) { c.APIURL = "http://u:p@api" }}
	for i, change := range tests {
		bad := c
		change(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestOAuthVerification(t *testing.T) {
	intro := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, ok := r.BasicAuth()
		if !ok || id != "client" || secret != "secret" {
			t.Error("missing introspection credentials")
			w.WriteHeader(401)
			return
		}
		if r.Method != http.MethodPost || r.FormValue("token_type_hint") != "access_token" {
			t.Error("invalid introspection request")
		}
		token := r.FormValue("token")
		data := map[string]any{"active": true, "sub": "alice", "aud": []string{"https://runner.example/mcp"}, "exp": time.Now().Add(time.Hour).Unix(), "scope": "runner:use"}
		switch token {
		case "inactive":
			data["active"] = false
		case "wrong-sub":
			data["sub"] = "bob"
		case "wrong-aud":
			data["aud"] = "other"
		case "expired":
			data["exp"] = time.Now().Add(-time.Minute).Unix()
		case "no-exp":
			delete(data, "exp")
		case "no-scope":
			data["scope"] = "read"
		}
		_ = json.NewEncoder(w).Encode(data)
	}))
	defer intro.Close()
	c := testConfig("http://runner-api", intro.URL)
	handler, err := newHandler(c, newAPI(c), intro.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token  string
		status int
	}{{"", 200}, {"inactive", 401}, {"wrong-sub", 401}, {"wrong-aud", 401}, {"expired", 401}, {"no-exp", 401}, {"no-scope", 403}, {"valid", 200}} {
		r := httptest.NewRequest(http.MethodPost, "http://example/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if tc.token != "" {
			r.Header.Set("Authorization", "Bearer "+tc.token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s: got %d, want %d: %s", tc.token, w.Code, tc.status, w.Body.String())
		}

	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://example/.well-known/oauth-protected-resource/mcp", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), c.IssuerURL) || !strings.Contains(w.Body.String(), c.ResourceURL) {
		t.Fatalf("metadata: %d %s", w.Code, w.Body.String())
	}
}

type bearerTransport struct{ base http.RoundTripper }

func (t bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer valid")
	return t.base.RoundTrip(r)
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
		case r.Method == "POST" && r.URL.Path == "/v1/conversations/conv-1/messages":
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
	intro := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"active":true,"sub":"alice","aud":"https://runner.example/mcp","exp":%d,"scope":"runner:use"}`, time.Now().Add(time.Hour).Unix())
	}))
	defer intro.Close()
	c := testConfig(api.URL, intro.URL)
	handler, err := newHandler(c, newAPI(c), intro.Client())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport{base: http.DefaultTransport}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	unauthClient := mcp.NewClient(&mcp.Implementation{Name: "anonymous", Version: "1"}, nil)
	anon, err := unauthClient.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer anon.Close()
	anonymousTools, err := anon.ListTools(context.Background(), nil)
	if err != nil || len(anonymousTools.Tools) != 4 {
		t.Fatalf("anonymous discovery: %#v %v", anonymousTools, err)
	}
	for _, tool := range anonymousTools.Tools {
		if _, ok := tool.Meta["securitySchemes"]; !ok {
			t.Fatalf("missing OAuth metadata: %s", tool.Name)
		}
	}
	denied, err := anon.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_tasks", Arguments: map[string]any{}})
	if err != nil || !denied.IsError || denied.Meta["mcp/www_authenticate"] == nil {
		t.Fatalf("anonymous call: %#v %v", denied, err)
	}
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 4 {
		t.Fatalf("list tools: %#v %v", tools, err)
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
	start := call("start_task", map[string]any{"repository_url": c.AllowedRepositories[0], "revision": "main", "prompt": "fix it", "request_id": "request-1"})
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
	if !strings.Contains(string(encoded), "conv-1") || strings.Contains(string(encoded), "other") {
		t.Fatalf("list: %s", encoded)
	}
	bad, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"conversation_id": "other", "prompt": "secret", "request_id": "request-3"}})
	if err != nil || !bad.IsError {
		t.Fatalf("unauthorized task accepted: %#v %v", bad, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if creates != 1 || len(messages) != 2 || messages[0]["clientMessageId"] != "request-1" || messages[1]["clientMessageId"] != "request-2" {
		t.Fatalf("API calls: creates=%d messages=%#v", creates, messages)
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
	in := startInput{RepositoryURL: c.AllowedRepositories[0], Revision: "main", Prompt: "work", RequestID: "retry-1"}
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
		t.Fatal("disallowed repository accepted")
	}
}
