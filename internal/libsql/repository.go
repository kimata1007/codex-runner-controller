package libsql

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kimata1007/codex-runner-controller/internal/conversation"
	"github.com/kimata1007/codex-runner-controller/internal/db"
	"github.com/kimata1007/codex-runner-controller/internal/session"
)

var _ conversation.Repository = (*Repository)(nil)

type Repository struct {
	client *Client
	userID string
	seq    uint64
}

func NewRepository(client *Client, userID string) *Repository {
	if userID == "" {
		userID = "default"
	}
	return &Repository{client: client, userID: userID}
}

func (r *Repository) Migrate(ctx context.Context) error {
	if err := r.client.ApplySchema(ctx, db.InitialSchema); err != nil {
		return err
	}
	columns, err := r.client.Exec(ctx, "SELECT name FROM pragma_table_info('messages') WHERE name = 'model'", nil, true)
	if err != nil || len(columns.Rows) > 0 {
		return err
	}
	_, err = r.client.Exec(ctx, "ALTER TABLE messages ADD COLUMN model TEXT NOT NULL DEFAULT ''", nil, false)
	if err != nil {
		// Another instance may have applied the same migration during startup.
		columns, checkErr := r.client.Exec(ctx, "SELECT name FROM pragma_table_info('messages') WHERE name = 'model'", nil, true)
		if checkErr == nil && len(columns.Rows) > 0 {
			return nil
		}
	}
	return err
}

func (r *Repository) CreateConversation(ctx context.Context) (conversation.Conversation, error) {
	return r.CreateConversationWithRepository(ctx, nil)
}

func (r *Repository) CreateConversationWithRepository(ctx context.Context, repository *conversation.RepositoryConfig) (conversation.Conversation, error) {
	if err := ctx.Err(); err != nil {
		return conversation.Conversation{}, err
	}

	now := time.Now().UTC()
	id := r.newID("conversation")
	_, err := r.client.Exec(ctx, `INSERT INTO conversations
		(id, user_id, title, status, codex_session_name, created_at, updated_at)
		VALUES (?, ?, '', 'active', ?, ?, ?)`, []Value{
		Text(id), Text(r.userID), Text(id), Text(now.Format(time.RFC3339Nano)), Text(now.Format(time.RFC3339Nano)),
	}, false)
	if err != nil {
		return conversation.Conversation{}, err
	}
	if repository != nil {
		if _, err := r.client.Exec(ctx, `INSERT INTO conversation_repositories (conversation_id, url, revision) VALUES (?, ?, ?)`, []Value{Text(id), Text(repository.URL), Text(repository.Revision)}, false); err != nil {
			return conversation.Conversation{}, err
		}
	}
	return conversation.Conversation{ID: id, Status: "active", CreatedAt: now, UpdatedAt: now, Repository: repository}, nil
}

func (r *Repository) GetConversation(ctx context.Context, id string) (conversation.Conversation, error) {
	result, err := r.client.Exec(ctx, `SELECT c.id, c.status, c.created_at, c.updated_at, r.url, r.revision
		FROM conversations c LEFT JOIN conversation_repositories r ON r.conversation_id = c.id
		WHERE c.id = ? AND c.user_id = ?`, []Value{Text(id), Text(r.userID)}, true)
	if err != nil {
		return conversation.Conversation{}, err
	}
	if len(result.Rows) == 0 {
		return conversation.Conversation{}, fmt.Errorf("%w: %s", conversation.ErrNotFound, id)
	}
	if len(result.Rows[0]) < 6 {
		return conversation.Conversation{}, fmt.Errorf("libsql: conversation row has %d columns", len(result.Rows[0]))
	}

	row := result.Rows[0]
	if row[1].Value == "archived" {
		return conversation.Conversation{}, fmt.Errorf("%w: %s", conversation.ErrArchived, id)
	}
	createdAt, err := parseTime(row[2])
	if err != nil {
		return conversation.Conversation{}, err
	}
	updatedAt, err := parseTime(row[3])
	if err != nil {
		return conversation.Conversation{}, err
	}
	if !updatedAt.Add(session.DefaultRetentionPeriod).After(time.Now().UTC()) {
		return conversation.Conversation{}, fmt.Errorf("%w: %s", conversation.ErrArchived, id)
	}
	value := conversation.Conversation{
		ID:        row[0].Value,
		Status:    row[1].Value,
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}
	if row[4].Type != "null" || row[5].Type != "null" {
		value.Repository = &conversation.RepositoryConfig{URL: row[4].Value, Revision: row[5].Value}
	}
	value.Messages, err = r.listMessages(ctx, id)
	if err != nil {
		return conversation.Conversation{}, err
	}
	return value, nil
}

func (r *Repository) ListConversations(ctx context.Context) ([]conversation.Conversation, error) {
	result, err := r.client.Exec(ctx, `SELECT c.id, c.status, c.created_at, c.updated_at,
		COALESCE((SELECT m.content FROM messages m WHERE m.conversation_id = c.id AND m.role = 'user' ORDER BY m.sequence LIMIT 1), c.title, '')
		FROM conversations c
		WHERE c.user_id = ? AND c.status != 'archived'
		AND julianday(c.updated_at) > julianday(?)
		ORDER BY c.updated_at DESC
		LIMIT 100`, []Value{Text(r.userID), Text(time.Now().UTC().Add(-session.DefaultRetentionPeriod).Format(time.RFC3339Nano))}, true)
	if err != nil {
		return nil, err
	}
	values := make([]conversation.Conversation, 0, len(result.Rows))
	for _, row := range result.Rows {
		if len(row) < 5 {
			return nil, fmt.Errorf("libsql: conversation list row has %d columns", len(row))
		}
		createdAt, err := parseTime(row[2])
		if err != nil {
			return nil, err
		}
		updatedAt, err := parseTime(row[3])
		if err != nil {
			return nil, err
		}
		value := conversation.Conversation{
			ID:        row[0].Value,
			Status:    row[1].Value,
			CreatedAt: createdAt,
			UpdatedAt: updatedAt,
			Title:     conversationTitle(row[4].Value),
		}
		values = append(values, value)
	}
	return values, nil
}

func (r *Repository) ListMessages(ctx context.Context, id string) ([]conversation.Message, error) {
	exists, err := r.conversationExists(ctx, id)
	if err != nil {
		return nil, err
	}
	if !exists {
		if _, err := r.GetConversation(ctx, id); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %s", conversation.ErrNotFound, id)
	}
	return r.listMessages(ctx, id)
}

func (r *Repository) listMessages(ctx context.Context, id string) ([]conversation.Message, error) {
	result, err := r.client.Exec(ctx, `SELECT messages.id, messages.conversation_id, messages.role, messages.content,
		messages.client_message_id, messages.status, messages.created_at, messages.model
		FROM messages
		JOIN conversations ON conversations.id = messages.conversation_id
		WHERE messages.conversation_id = ? AND conversations.user_id = ? AND conversations.status != 'archived'
		ORDER BY messages.sequence`, []Value{Text(id), Text(r.userID)}, true)
	if err != nil {
		return nil, err
	}

	messages := make([]conversation.Message, 0, len(result.Rows))
	for _, row := range result.Rows {
		message, err := messageFromRow(row)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, nil
}

func (r *Repository) CreateMessage(ctx context.Context, id string, input conversation.NewMessage) (conversation.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return conversation.Message{}, false, err
	}

	messageID := r.newID("message")
	now := time.Now().UTC()
	clientMessageID := Null()
	if input.ClientMessageID != "" {
		clientMessageID = Text(input.ClientMessageID)
	}
	result, err := r.client.Exec(ctx, `INSERT INTO messages
		(id, conversation_id, role, content, sequence, status, client_message_id, created_at, model)
		SELECT ?, ?, 'user', ?, COALESCE((SELECT MAX(sequence) FROM messages WHERE conversation_id = ?), 0) + 1,
		       'queued', ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM conversations WHERE id = ? AND user_id = ? AND status != 'archived'
			AND julianday(updated_at) > julianday(?))
		ON CONFLICT(conversation_id, client_message_id) DO NOTHING`, []Value{
		Text(messageID), Text(id), Text(input.Content), Text(id), clientMessageID, Text(now.Format(time.RFC3339Nano)), Text(input.Model), Text(id), Text(r.userID), Text(now.Add(-session.DefaultRetentionPeriod).Format(time.RFC3339Nano)),
	}, false)
	if err != nil {
		return conversation.Message{}, false, err
	}
	if result.AffectedRowCount > 0 {
		if _, err := r.client.Exec(ctx, `UPDATE conversations SET updated_at = ? WHERE id = ? AND user_id = ? AND status != 'archived'`, []Value{
			Text(now.Format(time.RFC3339Nano)), Text(id), Text(r.userID),
		}, false); err != nil {
			return conversation.Message{}, false, err
		}
		return conversation.Message{
			ID:              messageID,
			ConversationID:  id,
			Role:            "user",
			Content:         input.Content,
			Model:           input.Model,
			ClientMessageID: input.ClientMessageID,
			Status:          "queued",
			CreatedAt:       now,
		}, true, nil
	}

	exists, err := r.conversationExists(ctx, id)
	if err != nil {
		return conversation.Message{}, false, err
	}
	if !exists {
		if _, err := r.GetConversation(ctx, id); err != nil {
			return conversation.Message{}, false, err
		}
		return conversation.Message{}, false, fmt.Errorf("%w: %s", conversation.ErrNotFound, id)
	}
	if input.ClientMessageID == "" {
		return conversation.Message{}, false, fmt.Errorf("libsql: message was not inserted")
	}

	duplicate, err := r.client.Exec(ctx, `SELECT messages.id, messages.conversation_id, messages.role, messages.content,
		messages.client_message_id, messages.status, messages.created_at, messages.model
		FROM messages
		JOIN conversations ON conversations.id = messages.conversation_id
		WHERE messages.conversation_id = ? AND messages.client_message_id = ? AND conversations.user_id = ? AND conversations.status != 'archived'`, []Value{Text(id), Text(input.ClientMessageID), Text(r.userID)}, true)
	if err != nil {
		return conversation.Message{}, false, err
	}
	if len(duplicate.Rows) != 1 {
		return conversation.Message{}, false, fmt.Errorf("libsql: duplicate message was not found")
	}
	message, err := messageFromRow(duplicate.Rows[0])
	if err != nil {
		return conversation.Message{}, false, err
	}
	return message, false, nil
}

func (r *Repository) ClaimQueuedMessage(ctx context.Context, id string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	result, err := r.client.Exec(ctx, `UPDATE messages SET status = 'running'
		WHERE id = ? AND status = 'queued' AND role = 'user'
		AND NOT EXISTS (SELECT 1 FROM messages earlier WHERE earlier.conversation_id = messages.conversation_id
			AND earlier.role = 'user' AND earlier.status = 'queued' AND earlier.sequence < messages.sequence)
		AND NOT EXISTS (SELECT 1 FROM messages active WHERE active.conversation_id = messages.conversation_id
			AND active.role = 'user' AND active.status = 'running')`, []Value{Text(id)}, false)
	if err != nil {
		return false, err
	}
	return result.AffectedRowCount > 0, nil
}

func (r *Repository) ListQueuedConversationIDs(ctx context.Context) ([]string, error) {
	result, err := r.client.Exec(ctx, `SELECT DISTINCT conversation_id FROM messages
		WHERE role = 'user' AND status = 'queued' ORDER BY conversation_id`, nil, true)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(result.Rows))
	for _, row := range result.Rows {
		if len(row) == 0 {
			return nil, fmt.Errorf("libsql: queued conversation row has no columns")
		}
		ids = append(ids, row[0].Value)
	}
	return ids, nil
}

func (r *Repository) ClaimNextQueuedMessage(ctx context.Context, conversationID string) (conversation.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return conversation.Message{}, false, err
	}
	result, err := r.client.Exec(ctx, `UPDATE messages SET status = 'running'
		WHERE id = (
			SELECT id FROM messages
			WHERE conversation_id = ? AND role = 'user' AND status = 'queued'
			ORDER BY sequence LIMIT 1
		)
		AND status = 'queued'
		AND NOT EXISTS (SELECT 1 FROM messages active WHERE active.conversation_id = messages.conversation_id
			AND active.role = 'user' AND active.status = 'running')
		RETURNING id, conversation_id, role, content, client_message_id, status, created_at, model`, []Value{Text(conversationID)}, true)
	if err != nil {
		return conversation.Message{}, false, err
	}
	if len(result.Rows) == 0 {
		return conversation.Message{}, false, nil
	}
	message, err := messageFromRow(result.Rows[0])
	if err != nil {
		return conversation.Message{}, false, err
	}
	return message, true, nil
}

func (r *Repository) SetMessageStatus(ctx context.Context, id, status string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := r.client.Exec(ctx, `UPDATE messages SET status = ? WHERE id = ?`, []Value{Text(status), Text(id)}, false)
	if err != nil {
		return err
	}
	if result.AffectedRowCount == 0 {
		return fmt.Errorf("message %q not found", id)
	}
	return nil
}

func (r *Repository) conversationExists(ctx context.Context, id string) (bool, error) {
	result, err := r.client.Exec(ctx, `SELECT id FROM conversations WHERE id = ? AND user_id = ? AND status != 'archived' AND julianday(updated_at) > julianday(?)`, []Value{Text(id), Text(r.userID), Text(time.Now().UTC().Add(-session.DefaultRetentionPeriod).Format(time.RFC3339Nano))}, true)
	if err != nil {
		return false, err
	}
	return len(result.Rows) > 0, nil
}

func (r *Repository) newID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), atomic.AddUint64(&r.seq, 1))
}

func messageFromRow(row []Value) (conversation.Message, error) {
	if len(row) < 7 {
		return conversation.Message{}, fmt.Errorf("libsql: message row has %d columns", len(row))
	}
	createdAt, err := parseTime(row[6])
	if err != nil {
		return conversation.Message{}, err
	}
	message := conversation.Message{
		ID:             row[0].Value,
		ConversationID: row[1].Value,
		Role:           row[2].Value,
		Content:        row[3].Value,
		Status:         row[5].Value,
		CreatedAt:      createdAt,
	}
	if len(row) > 7 {
		message.Model = row[7].Value
	}
	if row[4].Type != "null" {
		message.ClientMessageID = row[4].Value
	}
	return message, nil
}

func parseTime(value Value) (time.Time, error) {
	if value.Type != "text" {
		return time.Time{}, fmt.Errorf("libsql: expected timestamp text, got %q", value.Type)
	}
	return time.Parse(time.RFC3339Nano, value.Value)
}

func conversationTitle(content string) string {
	content = strings.Join(strings.Fields(content), " ")
	runes := []rune(content)
	if len(runes) > 48 {
		return string(runes[:48]) + "…"
	}
	return content
}

// ArchiveConversation preserves a user's history while releasing its session resources.
func (r *Repository) ArchiveConversation(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := r.client.Exec(ctx, `UPDATE conversations SET status = 'archived', updated_at = ? WHERE id = ? AND user_id = ?`, []Value{
		Text(time.Now().UTC().Format(time.RFC3339Nano)), Text(id), Text(r.userID),
	}, false)
	if err != nil {
		return err
	}
	if result.AffectedRowCount == 0 {
		return fmt.Errorf("%w: %s", conversation.ErrNotFound, id)
	}
	return nil
}

func (r *Repository) TouchConversation(ctx context.Context, id string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	formatted := at.UTC().Format(time.RFC3339Nano)
	_, err := r.client.Exec(ctx, `UPDATE conversations SET updated_at =
		CASE WHEN julianday(updated_at) < julianday(?) THEN ? ELSE updated_at END
		WHERE id = ? AND user_id = ? AND status != 'archived'`, []Value{
		Text(formatted), Text(formatted), Text(id), Text(r.userID),
	}, false)
	return err
}

// ArchiveInactiveConversations never archives conversations with active queued,
// running, or approval-waiting work. Already archived records remain eligible
// for retries of the idempotent Kubernetes session cleanup.
func (r *Repository) ArchiveInactiveConversations(ctx context.Context, cutoff time.Time) ([]string, error) {
	formatted := cutoff.UTC().Format(time.RFC3339Nano)
	result, err := r.client.Exec(ctx, `SELECT c.id, c.status FROM conversations c
		WHERE c.user_id = ? AND julianday(c.updated_at) <= julianday(?)
		AND (c.status = 'archived' OR NOT EXISTS (
			SELECT 1 FROM runs r WHERE r.conversation_id = c.id
			AND r.status IN ('queued', 'running', 'waiting_approval')
		))`, []Value{Text(r.userID), Text(formatted)}, true)
	if err != nil {
		return nil, err
	}
	cleanup := make([]string, 0, len(result.Rows))
	for _, row := range result.Rows {
		if len(row) < 2 {
			return nil, fmt.Errorf("libsql: retention row has %d columns", len(row))
		}
		id := row[0].Value
		if row[1].Value != "archived" {
			updated, err := r.client.Exec(ctx, `UPDATE conversations SET status = 'archived'
				WHERE id = ? AND user_id = ? AND status != 'archived'
				AND julianday(updated_at) <= julianday(?)
				AND NOT EXISTS (SELECT 1 FROM runs WHERE conversation_id = ?
					AND status IN ('queued', 'running', 'waiting_approval'))`,
				[]Value{Text(id), Text(r.userID), Text(formatted), Text(id)}, false)
			if err != nil {
				return nil, err
			}
			if updated.AffectedRowCount == 0 {
				continue
			}
		}
		cleanup = append(cleanup, id)
	}
	return cleanup, nil
}
