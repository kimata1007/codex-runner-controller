package mcpserver

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kimata1007/codex-runner-controller/internal/memory"
	"github.com/kimata1007/codex-runner-controller/internal/runnerapi"
	"github.com/kimata1007/codex-runner-controller/internal/runs"
)

type apiRepository struct{ *memory.Repository }

func (r apiRepository) ListActiveRuns(context.Context, string) ([]runs.ActiveRun, error) {
	return []runs.ActiveRun{}, nil
}
func (r apiRepository) ListPendingApprovals(context.Context, string) ([]runs.Approval, error) {
	return []runs.Approval{}, nil
}

func TestRunnerAPIContract(t *testing.T) {
	repo := apiRepository{memory.NewRepository()}
	server := httptest.NewServer(runnerapi.NewRouter(runnerapi.NewHandler(runnerapi.HandlerDependencies{Repository: repo})))
	defer server.Close()
	c := testConfig(server.URL, "https://id.example/introspect")
	api := newAPI(c)
	input := startInput{RepositoryURL: c.AllowedRepositories[0], Revision: "main", Prompt: "first task", RequestID: "message-1"}
	started, err := api.start(context.Background(), input)
	if err != nil || started.Warning != "" || started.ConversationID == "" {
		t.Fatalf("start: %#v %v", started, err)
	}
	status, err := api.status(context.Background(), taskInput{ConversationID: started.ConversationID})
	if err != nil {
		t.Fatal(err)
	}
	if status.Messages == nil || status.ActiveRuns == nil || status.Approvals == nil {
		t.Fatalf("status: %#v", status)
	}
	sent, err := api.send(context.Background(), sendInput{ConversationID: started.ConversationID, Prompt: "follow up", RequestID: "message-2"})
	if err != nil || sent.ConversationID != started.ConversationID {
		t.Fatalf("send: %#v %v", sent, err)
	}
	if _, err = api.send(context.Background(), sendInput{ConversationID: started.ConversationID, Prompt: "follow up", RequestID: "message-2"}); err != nil {
		t.Fatal(err)
	}
	messages, err := repo.ListMessages(context.Background(), started.ConversationID)
	if err != nil || len(messages) != 2 || !strings.Contains(messages[1].Content, "follow up") {
		t.Fatalf("messages: %#v %v", messages, err)
	}
	listing, err := api.list(context.Background())
	if err != nil || len(listing.Conversations) != 1 {
		t.Fatalf("listing: %#v %v", listing, err)
	}
}
