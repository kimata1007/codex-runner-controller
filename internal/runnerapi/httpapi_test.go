package runnerapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kimata1007/codex-runner-controller/internal/conversation"
	"github.com/kimata1007/codex-runner-controller/internal/events"
	"github.com/kimata1007/codex-runner-controller/internal/memory"
	"github.com/kimata1007/codex-runner-controller/internal/runs"
	"github.com/kimata1007/codex-runner-controller/internal/session"
)

type activeRunRepository struct {
	conversation.Repository
	active []runs.ActiveRun
}

func (r activeRunRepository) ListActiveRuns(context.Context, string) ([]runs.ActiveRun, error) {
	return r.active, nil
}

func TestActiveRunsReconnectionChecksConversationExistence(t *testing.T) {
	base := memory.NewRepository()
	repository := activeRunRepository{Repository: base, active: []runs.ActiveRun{{ID: "run-1", Status: runs.StatusRunning}}}
	conversationValue, err := repository.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(NewHandler(HandlerDependencies{Repository: repository}))
	response := serveJSON(t, router, http.MethodGet, "/v1/conversations/"+conversationValue.ID+"/runs/active", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "run-1") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	missing := serveJSON(t, router, http.MethodGet, "/v1/conversations/missing/runs/active", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unknown conversation status=%d", missing.Code)
	}
	if err := base.ArchiveConversation(context.Background(), conversationValue.ID); err != nil {
		t.Fatal(err)
	}
	archived := serveJSON(t, router, http.MethodGet, "/v1/conversations/"+conversationValue.ID+"/runs/active", "")
	if archived.Code != http.StatusGone {
		t.Fatalf("archived conversation status=%d, want %d", archived.Code, http.StatusGone)
	}
}

func TestArchivedConversationIsGoneFromUIAndCannotBeResurrected(t *testing.T) {
	repository := memory.NewRepository()
	value, err := repository.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.ArchiveConversation(context.Background(), value.ID); err != nil {
		t.Fatal(err)
	}
	router := NewRouter(NewHandler(HandlerDependencies{Repository: repository}))
	for _, test := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/conversations/" + value.ID, ""},
		{http.MethodPost, "/v1/conversations/" + value.ID + "/messages", `{"content":"revive"}`},
	} {
		response := serveJSON(t, router, test.method, test.path, test.body)
		if response.Code != http.StatusGone {
			t.Fatalf("%s %s: status = %d, body = %s", test.method, test.path, response.Code, response.Body.String())
		}
	}
	response := serveJSON(t, router, http.MethodGet, "/v1/conversations", "")
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), value.ID) {
		t.Fatalf("archived conversation visible in UI list: %s", response.Body.String())
	}
}

func TestHealth(t *testing.T) {
	router := newTestRouter()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)

	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "application/json" {
		t.Fatalf("content type = %q, want application/json", contentType)
	}
}

func TestRoutesUseExpectedHTTPMethods(t *testing.T) {
	router := newTestRouter()

	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "health rejects post", method: http.MethodPost, path: "/healthz"},
		{name: "conversation rejects post", method: http.MethodPost, path: "/v1/conversations/conversation-1"},
		{name: "messages rejects put", method: http.MethodPut, path: "/v1/conversations/conversation-1/messages"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusMethodNotAllowed)
			}
		})
	}
}

func TestCreateConversationAndMessage(t *testing.T) {
	router := newTestRouter()

	createConversationResponse := serveJSON(t, router, http.MethodPost, "/v1/conversations", "")
	if createConversationResponse.Code != http.StatusCreated {
		t.Fatalf("create conversation status = %d, want %d", createConversationResponse.Code, http.StatusCreated)
	}

	var conversation conversationResponse
	decodeResponse(t, createConversationResponse, &conversation)
	if conversation.ID == "" {
		t.Fatal("conversation id is empty")
	}

	createMessageResponse := serveJSON(t, router, http.MethodPost, "/v1/conversations/"+conversation.ID+"/messages", `{"content":"hello","clientMessageId":"client-1"}`)
	if createMessageResponse.Code != http.StatusAccepted {
		t.Fatalf("create message status = %d, want %d", createMessageResponse.Code, http.StatusAccepted)
	}

	duplicateResponse := serveJSON(t, router, http.MethodPost, "/v1/conversations/"+conversation.ID+"/messages", `{"content":"hello","clientMessageId":"client-1"}`)
	if duplicateResponse.Code != http.StatusOK {
		t.Fatalf("duplicate message status = %d, want %d", duplicateResponse.Code, http.StatusOK)
	}

	messagesResponse := serveJSON(t, router, http.MethodGet, "/v1/conversations/"+conversation.ID+"/messages", "")
	if messagesResponse.Code != http.StatusOK {
		t.Fatalf("list messages status = %d, want %d", messagesResponse.Code, http.StatusOK)
	}
	var payload struct {
		Messages []messageResponse `json:"messages"`
	}
	decodeResponse(t, messagesResponse, &payload)
	if len(payload.Messages) != 1 {
		t.Fatalf("message count = %d, want 1", len(payload.Messages))
	}
}

func TestCreateConversationPersistsRepositoryConfiguration(t *testing.T) {
	router := newTestRouter()
	response := serveJSON(t, router, http.MethodPost, "/v1/conversations", `{"repository":{"url":"https://example.test/repo.git","revision":"main"}}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var value conversationResponse
	decodeResponse(t, response, &value)
	if value.Repository == nil || value.Repository.URL != "https://example.test/repo.git" || value.Repository.Revision != "main" {
		t.Fatalf("repository = %+v", value.Repository)
	}
}

func TestCreateConversationRejectsIncompleteRepositoryConfiguration(t *testing.T) {
	response := serveJSON(t, newTestRouter(), http.MethodPost, "/v1/conversations", `{"repository":{"url":"https://example.test/repo.git"}}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestCreateMessagePassesRepositoryConfigurationToActivator(t *testing.T) {
	activator := &fakeSessionActivator{}
	router := NewRouter(NewHandler(HandlerDependencies{Repository: memory.NewRepository(), Activator: activator}))
	conversationRecorder := serveJSON(t, router, http.MethodPost, "/v1/conversations", `{"repository":{"url":"https://example.test/repo.git","revision":"main"}}`)
	var value conversationResponse
	decodeResponse(t, conversationRecorder, &value)
	response := serveJSON(t, router, http.MethodPost, "/v1/conversations/"+value.ID+"/messages", `{"content":"hello"}`)
	if response.Code != http.StatusAccepted {
		t.Fatalf("message status = %d, want %d", response.Code, http.StatusAccepted)
	}
	if activator.repository == nil || activator.repository.URL != "https://example.test/repo.git" || activator.repository.Revision != "main" {
		t.Fatalf("activated repository = %+v", activator.repository)
	}
}

func TestCreateMessageActivatesSessionBeforeRun(t *testing.T) {
	activator := &fakeSessionActivator{}
	router := NewRouter(NewHandler(HandlerDependencies{Repository: memory.NewRepository(), Activator: activator}))
	conversationRecorder := serveJSON(t, router, http.MethodPost, "/v1/conversations", "")
	var value conversationResponse
	decodeResponse(t, conversationRecorder, &value)

	response := serveJSON(t, router, http.MethodPost, "/v1/conversations/"+value.ID+"/messages", `{"content":"hello"}`)
	if response.Code != http.StatusAccepted {
		t.Fatalf("message status = %d, want %d", response.Code, http.StatusAccepted)
	}
	if activator.conversationID != value.ID {
		t.Fatalf("activated conversation = %q, want %q", activator.conversationID, value.ID)
	}
}

func TestCreateMessageReturnsUnavailableWhenSessionActivationFails(t *testing.T) {
	activator := &fakeSessionActivator{err: errors.New("activation failed")}
	repository := memory.NewRepository()
	router := NewRouter(NewHandler(HandlerDependencies{Repository: repository, Activator: activator}))
	conversationRecorder := serveJSON(t, router, http.MethodPost, "/v1/conversations", "")
	var value conversationResponse
	decodeResponse(t, conversationRecorder, &value)

	response := serveJSON(t, router, http.MethodPost, "/v1/conversations/"+value.ID+"/messages", `{"content":"hello"}`)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("message status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
}

func TestCreateMessageRetryDoesNotStartDuplicateRun(t *testing.T) {
	repository := memory.NewRepository()
	dispatcher := &countingDispatcher{}
	router := NewRouter(NewHandler(HandlerDependencies{Repository: repository, Dispatcher: dispatcher}))
	conversationRecorder := serveJSON(t, router, http.MethodPost, "/v1/conversations", "")
	var value conversationResponse
	decodeResponse(t, conversationRecorder, &value)
	path := "/v1/conversations/" + value.ID + "/messages"
	requestBody := `{"content":"hello","clientMessageId":"client-1"}`
	first := serveJSON(t, router, http.MethodPost, path, requestBody)
	second := serveJSON(t, router, http.MethodPost, path, requestBody)
	if first.Code != http.StatusAccepted || second.Code != http.StatusOK {
		t.Fatalf("statuses = %d, %d; want %d, %d", first.Code, second.Code, http.StatusAccepted, http.StatusOK)
	}
	if dispatcher.calls != 1 {
		t.Fatalf("dispatch calls = %d, want 1", dispatcher.calls)
	}
	messages, err := repository.ListMessages(context.Background(), value.ID)
	if err != nil || len(messages) != 1 || messages[0].Status != "running" {
		t.Fatalf("messages = %+v, err = %v", messages, err)
	}
}

type countingDispatcher struct{ calls int }

func (d *countingDispatcher) Dispatch(_ context.Context, conversationID, messageID, threadID, text string, _ ...string) (runs.Run, error) {
	d.calls++
	return runs.Run{ID: "run-1", ConversationID: conversationID, MessageID: messageID, ThreadID: "thread-1", Status: runs.StatusRunning}, nil
}

type fakeSessionActivator struct {
	conversationID string
	repository     *session.Repository
	err            error
}

func (f *fakeSessionActivator) Activate(_ context.Context, activation session.Activation) error {
	f.conversationID = activation.ConversationID
	f.repository = activation.Repository
	return f.err
}

func TestMissingConversationReturnsNotFound(t *testing.T) {
	response := serveJSON(t, newTestRouter(), http.MethodGet, "/v1/conversations/missing", "")
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestRepositoryFailureReturnsInternalServerError(t *testing.T) {
	router := NewRouter(NewHandler(HandlerDependencies{Repository: failingRepository{}}))
	response := serveJSON(t, router, http.MethodPost, "/v1/conversations", "")
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusInternalServerError)
	}
}

type fakeRunEventStore struct {
	event runs.Event
}

func (s *fakeRunEventStore) AppendEvent(_ context.Context, runID, eventType, payload string) (runs.Event, error) {
	s.event = runs.Event{ID: "event-1", RunID: runID, Sequence: 1, EventType: eventType, Payload: payload, CreatedAt: time.Now().UTC()}
	return s.event, nil
}

func (s *fakeRunEventStore) ListEvents(_ context.Context, runID string, after int64) ([]runs.Event, error) {
	if s.event.RunID == runID && s.event.Sequence > after {
		return []runs.Event{s.event}, nil
	}
	return nil, nil
}

type fakeRunEventPublisher struct {
	*events.Broker
	events []runs.Event
}

func (p *fakeRunEventPublisher) Publish(event runs.Event) {
	p.events = append(p.events, event)
	p.Broker.Publish(event)
}

func TestReceiveAppServerRunEventPersistsAndPublishes(t *testing.T) {
	store := &fakeRunEventStore{}
	publisher := &fakeRunEventPublisher{Broker: events.NewBroker()}
	handler := NewHandler(HandlerDependencies{Repository: memory.NewRepository(), EventStore: store, EventHub: publisher})
	request := httptest.NewRequest(http.MethodPost, "/internal/runs/run-1/events", strings.NewReader(`{"eventType":"item/updated","payload":{"text":"done"}}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()

	NewRouter(handler).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if store.event.RunID != "run-1" || store.event.EventType != "item/updated" || store.event.Payload != `{"text":"done"}` {
		t.Fatalf("stored event = %+v", store.event)
	}
	if len(publisher.events) != 1 || publisher.events[0].ID != "event-1" {
		t.Fatalf("published events = %+v", publisher.events)
	}
	var response runs.Event
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Sequence != 1 {
		t.Fatalf("response = %+v", response)
	}
}

func TestReceiveAppServerRunEventRequiresEventType(t *testing.T) {
	handler := NewHandler(HandlerDependencies{Repository: memory.NewRepository(), EventStore: &fakeRunEventStore{}, EventHub: &fakeRunEventPublisher{Broker: events.NewBroker()}})
	request := httptest.NewRequest(http.MethodPost, "/internal/runs/run-1/events", strings.NewReader(`{"payload":{}}`))
	recorder := httptest.NewRecorder()

	NewRouter(handler).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
}

type approvalListRepository struct {
	conversation.Repository
	approvals []runs.Approval
}

func (r approvalListRepository) ListPendingApprovals(context.Context, string) ([]runs.Approval, error) {
	return r.approvals, nil
}

func TestListPendingApprovalsForConversation(t *testing.T) {
	repository := approvalListRepository{
		Repository: memory.NewRepository(),
		approvals:  []runs.Approval{{RunID: "run-1", RequestID: "17", Method: "item/commandExecution/requestApproval", Params: json.RawMessage(`{"command":"go test ./..."}`)}},
	}
	conversationValue, err := repository.CreateConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(NewHandler(HandlerDependencies{Repository: repository}))
	response := serveJSON(t, router, http.MethodGet, "/v1/conversations/"+conversationValue.ID+"/approvals", "")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Approvals []runs.Approval `json:"approvals"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Approvals) != 1 || body.Approvals[0].RunID != "run-1" || body.Approvals[0].RequestID != "17" {
		t.Fatalf("approvals = %+v", body.Approvals)
	}
}

type failingRepository struct{}

func (failingRepository) CreateConversation(context.Context) (conversation.Conversation, error) {
	return conversation.Conversation{}, errors.New("database unavailable")
}

func (failingRepository) GetConversation(context.Context, string) (conversation.Conversation, error) {
	return conversation.Conversation{}, errors.New("database unavailable")
}

func (failingRepository) ListMessages(context.Context, string) ([]conversation.Message, error) {
	return nil, errors.New("database unavailable")
}

func (failingRepository) CreateMessage(context.Context, string, conversation.NewMessage) (conversation.Message, bool, error) {
	return conversation.Message{}, false, errors.New("database unavailable")
}

func newTestRouter() http.Handler {
	return NewRouter(NewHandler(HandlerDependencies{Repository: memory.NewRepository()}))
}

func serveJSON(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeResponse(t *testing.T, recorder *httptest.ResponseRecorder, destination any) {
	t.Helper()
	if err := json.NewDecoder(recorder.Body).Decode(destination); err != nil {
		t.Fatalf("decode response: %v", err)
	}
}
