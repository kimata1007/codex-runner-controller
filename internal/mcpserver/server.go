package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type startInput struct {
	RepositoryURL  string `json:"repository_url,omitempty" jsonschema:"Optional repository URL; provide together with revision"`
	Revision       string `json:"revision,omitempty" jsonschema:"Git branch tag or commit; provide together with repository_url"`
	Prompt         string `json:"prompt" jsonschema:"Task to delegate to Codex"`
	Context        string `json:"context,omitempty" jsonschema:"Optional relevant context from the conversation to include with the task; provide it when available"`
	RequestID      string `json:"request_id" jsonschema:"Unique stable ID for the first message; reuse it if retrying"`
	ConversationID string `json:"conversation_id,omitempty" jsonschema:"Conversation ID returned by a previous partial attempt; use when retrying"`
}
type sendInput struct {
	ConversationID string `json:"conversation_id" jsonschema:"Conversation ID"`
	Prompt         string `json:"prompt" jsonschema:"Additional instruction for Codex"`
	RequestID      string `json:"request_id" jsonschema:"Unique stable ID for this message; reuse it when retrying"`
}
type taskInput struct {
	ConversationID string `json:"conversation_id" jsonschema:"Conversation ID"`
}
type taskOutput struct {
	ConversationID string `json:"conversation_id"`
	Result         any    `json:"result,omitempty"`
	Warning        string `json:"warning,omitempty"`
}
type statusOutput struct {
	Conversation any `json:"conversation"`
	Messages     any `json:"messages"`
	ActiveRuns   any `json:"active_runs"`
	Approvals    any `json:"approvals"`
}
type listOutput struct {
	Conversations []conversation `json:"conversations"`
}

func validMessage(prompt, id string) error {
	if strings.TrimSpace(prompt) == "" || len(prompt) > 100000 {
		return errors.New("prompt must contain between 1 and 100000 bytes")
	}
	if !validID.MatchString(id) {
		return errors.New("request_id must be 1-128 letters, digits, underscores or hyphens")
	}
	return nil
}

func (a *apiClient) start(ctx context.Context, in startInput) (taskOutput, error) {
	if err := validMessage(in.Prompt, in.RequestID); err != nil {
		return taskOutput{}, err
	}
	prompt := in.Prompt
	if in.Context != "" {
		prompt = "Context:\n" + in.Context + "\n\nTask:\n" + in.Prompt
		if len(prompt) > 100000 {
			return taskOutput{}, errors.New("combined prompt and context must not exceed 100000 bytes")
		}
	}
	if strings.TrimSpace(in.RepositoryURL) != in.RepositoryURL || strings.HasPrefix(in.RepositoryURL, "-") || strings.ContainsAny(in.RepositoryURL, "\r\n\x00") || strings.TrimSpace(in.Revision) != in.Revision || (in.RepositoryURL == "") != (in.Revision == "") || strings.HasPrefix(in.Revision, "-") || strings.ContainsAny(in.Revision, "\r\n\x00") || len(in.Revision) > 512 {
		return taskOutput{}, errors.New("repository_url and revision must be provided together")
	}
	var repo *repository
	if in.RepositoryURL != "" {
		repo = &repository{URL: in.RepositoryURL, Revision: in.Revision}
	}
	id := in.ConversationID
	if id == "" {
		var c conversation
		err := a.call(ctx, http.MethodPost, "/v1/conversations", map[string]any{"repository": repo}, &c)
		if err != nil {
			return taskOutput{}, fmt.Errorf("conversation creation failed; outcome may be unknown; check list_tasks before retrying: %w", err)
		}
		if !validID.MatchString(c.ID) {
			return taskOutput{}, errors.New("Runner API returned an invalid conversation ID; check list_tasks before retrying")
		}
		id = c.ID
	} else {
		c, err := a.getConversation(ctx, id)
		if err != nil {
			return taskOutput{}, err
		}
		if (repo == nil) != (c.Repository == nil) || (repo != nil && (c.Repository.URL != repo.URL || c.Repository.Revision != repo.Revision)) {
			return taskOutput{}, errors.New("conversation repository or revision does not match")
		}
	}
	result, err := a.send(ctx, sendInput{ConversationID: id, Prompt: prompt, RequestID: in.RequestID})
	if err != nil {
		return taskOutput{ConversationID: id, Warning: "Message submission failed or its outcome is unknown. Check task status and retry start_task with this conversation_id and the same request_id: " + err.Error()}, nil
	}
	return result, nil
}

func (a *apiClient) send(ctx context.Context, in sendInput) (taskOutput, error) {
	if err := validMessage(in.Prompt, in.RequestID); err != nil {
		return taskOutput{}, err
	}
	if _, err := a.getConversation(ctx, in.ConversationID); err != nil {
		return taskOutput{}, err
	}
	var result any
	err := a.call(ctx, http.MethodPost, "/v1/conversations/"+url.PathEscape(in.ConversationID)+"/messages", map[string]string{"content": in.Prompt, "clientMessageId": in.RequestID}, &result)
	if err != nil {
		return taskOutput{}, fmt.Errorf("message submission failed or outcome unknown; check status and retry with the same request_id: %w", err)
	}
	return taskOutput{ConversationID: in.ConversationID, Result: result}, nil
}

func (a *apiClient) status(ctx context.Context, in taskInput) (statusOutput, error) {
	c, err := a.getConversation(ctx, in.ConversationID)
	if err != nil {
		return statusOutput{}, err
	}
	path := "/v1/conversations/" + url.PathEscape(in.ConversationID)
	var out statusOutput
	out.Conversation = c
	for _, pair := range []struct {
		path string
		dest *any
	}{{"/messages", &out.Messages}, {"/runs/active", &out.ActiveRuns}, {"/approvals", &out.Approvals}} {
		if err := a.call(ctx, http.MethodGet, path+pair.path, nil, pair.dest); err != nil {
			return statusOutput{}, err
		}
	}
	return out, nil
}

func (a *apiClient) list(ctx context.Context) (listOutput, error) {
	var data struct {
		Conversations []struct {
			ID string `json:"id"`
		} `json:"conversations"`
	}
	if err := a.call(ctx, http.MethodGet, "/v1/conversations", nil, &data); err != nil {
		return listOutput{}, err
	}
	out := listOutput{Conversations: []conversation{}}
	for _, item := range data.Conversations {
		c, err := a.getConversation(ctx, item.ID)
		if err != nil {
			// Ignore conversations archived between listing and retrieval.
			var apiErr *APIError
			if errors.As(err, &apiErr) && (apiErr.Status == 404 || apiErr.Status == 410) {
				continue
			}
			return listOutput{}, err
		}
		out.Conversations = append(out.Conversations, *c)
	}
	return out, nil
}

func toolLog(ctx context.Context, name, conversationID string, err error) {
	result := "ok"
	if err != nil {
		result = "error"
	}
	slog.InfoContext(ctx, "MCP tool", "tool", name, "conversation_id", conversationID, "result", result)
}

// NewHandler builds a single-user Streamable HTTP MCP endpoint. Access must be restricted by the deployment.
func NewHandler(c Config) (http.Handler, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return newHandler(newAPI(c)), nil
}

func newHandler(api *apiClient) http.Handler {
	s := mcp.NewServer(&mcp.Implementation{Name: "codex-runner", Version: "1.0.0"}, nil)
	security := mcp.Meta{"securitySchemes": []map[string]any{{"type": "noauth"}}}
	read := &mcp.ToolAnnotations{ReadOnlyHint: true}
	write := &mcp.ToolAnnotations{ReadOnlyHint: false}
	mcp.AddTool(s, &mcp.Tool{Name: "start_task", Description: "Start a Codex task, optionally specifying a repository and revision. Include relevant context from the conversation in context when available. Returns a conversation ID without waiting for completion. Use a unique request_id, and if a partial result contains a conversation_id retry with that ID, the same request_id and the same prompt and context.", Annotations: write, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, in startInput) (*mcp.CallToolResult, taskOutput, error) {
		out, err := api.start(ctx, in)
		if out.Warning != "" {
			toolLog(ctx, "start_task", out.ConversationID, errors.New("submission uncertain"))
		} else {
			toolLog(ctx, "start_task", out.ConversationID, err)
		}
		return nil, out, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "send_message", Description: "Send an additional instruction to an accessible task. Reuse the same request_id for retries.", Annotations: write, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, in sendInput) (*mcp.CallToolResult, taskOutput, error) {
		out, err := api.send(ctx, in)
		toolLog(ctx, "send_message", in.ConversationID, err)
		return nil, out, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "get_task", Description: "Get conversation, messages, active runs and pending approvals. Approvals must be decided in the PWA.", Annotations: read, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskInput) (*mcp.CallToolResult, statusOutput, error) {
		out, err := api.status(ctx, in)
		toolLog(ctx, "get_task", in.ConversationID, err)
		return nil, out, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "list_tasks", Description: "List available conversations, including those without a repository.", Annotations: read, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listOutput, error) {
		out, err := api.list(ctx)
		toolLog(ctx, "list_tasks", "", err)
		return nil, out, err
	})
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	mux := http.NewServeMux()
	mux.Handle("/mcp", stream)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > 1<<20 {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		mux.ServeHTTP(w, r)
	})
}
