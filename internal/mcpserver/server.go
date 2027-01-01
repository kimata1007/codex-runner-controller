package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

type startInput struct {
	RepositoryURL  string `json:"repository_url" jsonschema:"Exact allowed HTTPS repository URL"`
	Revision       string `json:"revision" jsonschema:"Git branch tag or commit to check out"`
	Prompt         string `json:"prompt" jsonschema:"Task to delegate to Codex"`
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
	if !slices.Contains(a.repositories, in.RepositoryURL) {
		return taskOutput{}, errors.New("repository is not allowed")
	}
	if strings.TrimSpace(in.Revision) != in.Revision || in.Revision == "" || strings.HasPrefix(in.Revision, "-") || strings.ContainsAny(in.Revision, "\r\n\x00") || len(in.Revision) > 512 {
		return taskOutput{}, errors.New("revision is required")
	}
	id := in.ConversationID
	if id == "" {
		var c conversation
		err := a.call(ctx, http.MethodPost, "/v1/conversations", map[string]any{"repository": repository{URL: in.RepositoryURL, Revision: in.Revision}}, &c)
		if err != nil {
			return taskOutput{}, fmt.Errorf("conversation creation failed; outcome may be unknown; check list_tasks before retrying: %w", err)
		}
		if !validID.MatchString(c.ID) {
			return taskOutput{}, errors.New("Runner API returned an invalid conversation ID; check list_tasks before retrying")
		}
		id = c.ID
	} else {
		c, err := a.allowed(ctx, id)
		if err != nil {
			return taskOutput{}, err
		}
		if c.Repository.URL != in.RepositoryURL || c.Repository.Revision != in.Revision {
			return taskOutput{}, errors.New("conversation repository or revision does not match")
		}
	}
	result, err := a.send(ctx, sendInput{ConversationID: id, Prompt: in.Prompt, RequestID: in.RequestID})
	if err != nil {
		return taskOutput{ConversationID: id, Warning: "Message submission failed or its outcome is unknown. Check task status and retry start_task with this conversation_id and the same request_id: " + err.Error()}, nil
	}
	return result, nil
}

func (a *apiClient) send(ctx context.Context, in sendInput) (taskOutput, error) {
	if err := validMessage(in.Prompt, in.RequestID); err != nil {
		return taskOutput{}, err
	}
	if _, err := a.allowed(ctx, in.ConversationID); err != nil {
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
	c, err := a.allowed(ctx, in.ConversationID)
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
		c, err := a.allowed(ctx, item.ID)
		if err != nil {
			// A failure to retrieve any conversation may hide allowed tasks. Only skip
			// explicit access denials and disappeared conversations.
			var apiErr *APIError
			if errors.As(err, &apiErr) && (apiErr.Status == 404 || apiErr.Status == 410) {
				continue
			}
			if err.Error() == "conversation is not accessible" {
				continue
			}
			return listOutput{}, err
		}
		out.Conversations = append(out.Conversations, *c)
	}
	return out, nil
}

func toolLog(ctx context.Context, name, conversationID string, err error) {
	principal := "unknown"
	if info := auth.TokenInfoFromContext(ctx); info != nil {
		principal = info.UserID
	}
	result := "ok"
	if err != nil {
		result = "error"
	}
	slog.Info("MCP tool", "subject", principal, "tool", name, "conversation_id", conversationID, "result", result)
}

// NewHandler builds a single-tenant OAuth-protected Streamable HTTP MCP endpoint.
func NewHandler(c Config) (http.Handler, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return newHandler(c, newAPI(c), &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
}

func newHandler(c Config, api *apiClient, verifierClient *http.Client) (http.Handler, error) {
	s := mcp.NewServer(&mcp.Implementation{Name: "codex-runner", Version: "1.0.0"}, nil)
	resource, _ := url.Parse(c.ResourceURL)
	metadataURL := resource.Scheme + "://" + resource.Host + "/.well-known/oauth-protected-resource/mcp"
	security := mcp.Meta{"securitySchemes": []map[string]any{{"type": "oauth2", "scopes": []string{scope}}}}
	authenticate := func(ctx context.Context) *mcp.CallToolResult {
		if auth.TokenInfoFromContext(ctx) != nil {
			return nil
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Authentication required."}}, Meta: mcp.Meta{"mcp/www_authenticate": []string{fmt.Sprintf(`Bearer resource_metadata=%q, error="invalid_token", error_description="Sign in to use Codex Runner"`, metadataURL)}}}
	}
	read := &mcp.ToolAnnotations{ReadOnlyHint: true}
	write := &mcp.ToolAnnotations{ReadOnlyHint: false}
	mcp.AddTool(s, &mcp.Tool{Name: "start_task", Description: "Start a Codex task in an allowed repository. Returns a conversation ID without waiting for completion. Use a unique request_id, and if a partial result contains a conversation_id retry with that ID and the same request_id.", Annotations: write, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, in startInput) (*mcp.CallToolResult, taskOutput, error) {
		if denied := authenticate(ctx); denied != nil {
			return denied, taskOutput{}, nil
		}
		out, err := api.start(ctx, in)
		if out.Warning != "" {
			toolLog(ctx, "start_task", out.ConversationID, errors.New("submission uncertain"))
		} else {
			toolLog(ctx, "start_task", out.ConversationID, err)
		}
		return nil, out, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "send_message", Description: "Send an additional instruction to an accessible task. Reuse the same request_id for retries.", Annotations: write, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, in sendInput) (*mcp.CallToolResult, taskOutput, error) {
		if denied := authenticate(ctx); denied != nil {
			return denied, taskOutput{}, nil
		}
		out, err := api.send(ctx, in)
		toolLog(ctx, "send_message", in.ConversationID, err)
		return nil, out, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "get_task", Description: "Get conversation, messages, active runs and pending approvals. Approvals must be decided in the PWA.", Annotations: read, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, in taskInput) (*mcp.CallToolResult, statusOutput, error) {
		if denied := authenticate(ctx); denied != nil {
			return denied, statusOutput{}, nil
		}
		out, err := api.status(ctx, in)
		toolLog(ctx, "get_task", in.ConversationID, err)
		return nil, out, err
	})
	mcp.AddTool(s, &mcp.Tool{Name: "list_tasks", Description: "List accessible conversations in allowed repositories.", Annotations: read, Meta: security}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listOutput, error) {
		if denied := authenticate(ctx); denied != nil {
			return denied, listOutput{}, nil
		}
		out, err := api.list(ctx)
		toolLog(ctx, "list_tasks", "", err)
		return nil, out, err
	})
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	protected := auth.RequireBearerToken(verifier(c, verifierClient), &auth.RequireBearerTokenOptions{ResourceMetadataURL: metadataURL, Scopes: []string{scope}})(stream)
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			stream.ServeHTTP(w, r)
			return
		}
		protected.ServeHTTP(w, r)
	}))
	mux.Handle("/.well-known/oauth-protected-resource/mcp", auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{Resource: c.ResourceURL, AuthorizationServers: []string{c.IssuerURL}, ScopesSupported: []string{scope}, BearerMethodsSupported: []string{"header"}, ResourceName: "Codex Runner"}))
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
	}), nil
}
