package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"local-k8s-gitops-platform/shared/platform/httpx"
	"local-k8s-gitops-platform/shared/platform/security"
)

type conversationStore interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	TeamID    string    `json:"teamId"`
	UserID    string    `json:"userId"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type storedMessage struct {
	ID             string          `json:"id"`
	ConversationID string          `json:"conversationId"`
	Role           string          `json:"role"`
	Content        string          `json:"content"`
	Metadata       json.RawMessage `json:"metadata"`
	CreatedAt      time.Time       `json:"createdAt"`
}

func migrateConversations(ctx context.Context, db conversationStore) error {
	_, err := db.Exec(ctx, `
CREATE TABLE IF NOT EXISTS agent_conversations (
	id TEXT PRIMARY KEY,
	team_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	title TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	archived_at TIMESTAMPTZ NULL
);
CREATE INDEX IF NOT EXISTS agent_conversations_user_idx ON agent_conversations(team_id, user_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS agent_messages (
	id TEXT PRIMARY KEY,
	conversation_id TEXT NOT NULL REFERENCES agent_conversations(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	content TEXT NOT NULL,
	metadata JSONB NOT NULL DEFAULT '{}',
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS agent_messages_conversation_idx ON agent_messages(conversation_id, created_at);
`)
	return err
}

func (a *app) listConversations(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	rows, err := a.db.Query(r.Context(), `SELECT id, title, team_id, user_id, created_at, updated_at FROM agent_conversations WHERE team_id=$1 AND user_id=$2 AND archived_at IS NULL ORDER BY updated_at DESC`, claims.TeamID, claims.UserID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	items := []conversation{}
	for rows.Next() {
		var item conversation
		if err := rows.Scan(&item.ID, &item.Title, &item.TeamID, &item.UserID, &item.CreatedAt, &item.UpdatedAt); err != nil {
			httpx.Error(w, http.StatusInternalServerError, err)
			return
		}
		items = append(items, item)
	}
	httpx.JSON(w, http.StatusOK, items)
}

func (a *app) createConversation(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	var req struct {
		Title string `json:"title"`
	}
	_ = httpx.Decode(r, &req)
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		req.Title = "New chat"
	}
	item, err := a.insertConversation(r.Context(), claims.TeamID, claims.UserID, req.Title)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, item)
}

func (a *app) getConversation(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	item, err := a.findConversation(r.Context(), r.PathValue("id"), claims.TeamID, claims.UserID)
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("conversation not found"))
		return
	}
	messages, err := a.listMessages(r.Context(), item.ID, claims.TeamID, claims.UserID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"conversation": item, "messages": messages})
}

func (a *app) deleteConversation(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	_, err := a.db.Exec(r.Context(), `UPDATE agent_conversations SET archived_at=now(), updated_at=now() WHERE id=$1 AND team_id=$2 AND user_id=$3`, r.PathValue("id"), claims.TeamID, claims.UserID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (a *app) clearConversation(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	item, err := a.findConversation(r.Context(), r.PathValue("id"), claims.TeamID, claims.UserID)
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("conversation not found"))
		return
	}
	if _, err := a.db.Exec(r.Context(), `DELETE FROM agent_messages WHERE conversation_id=$1`, item.ID); err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	_, _ = a.db.Exec(r.Context(), `UPDATE agent_conversations SET updated_at=now() WHERE id=$1`, item.ID)
	httpx.JSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (a *app) insertConversation(ctx context.Context, teamID, userID, title string) (conversation, error) {
	item := conversation{ID: security.NewID(), Title: title, TeamID: teamID, UserID: userID}
	err := a.db.QueryRow(ctx, `INSERT INTO agent_conversations (id, team_id, user_id, title) VALUES ($1,$2,$3,$4) RETURNING created_at, updated_at`, item.ID, teamID, userID, title).Scan(&item.CreatedAt, &item.UpdatedAt)
	return item, err
}

func (a *app) findConversation(ctx context.Context, id, teamID, userID string) (conversation, error) {
	var item conversation
	err := a.db.QueryRow(ctx, `SELECT id, title, team_id, user_id, created_at, updated_at FROM agent_conversations WHERE id=$1 AND team_id=$2 AND user_id=$3 AND archived_at IS NULL`, id, teamID, userID).
		Scan(&item.ID, &item.Title, &item.TeamID, &item.UserID, &item.CreatedAt, &item.UpdatedAt)
	return item, err
}

func (a *app) listMessages(ctx context.Context, conversationID, teamID, userID string) ([]storedMessage, error) {
	if _, err := a.findConversation(ctx, conversationID, teamID, userID); err != nil {
		return nil, err
	}
	rows, err := a.db.Query(ctx, `SELECT id, conversation_id, role, content, metadata, created_at FROM agent_messages WHERE conversation_id=$1 ORDER BY created_at`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []storedMessage{}
	for rows.Next() {
		var item storedMessage
		if err := rows.Scan(&item.ID, &item.ConversationID, &item.Role, &item.Content, &item.Metadata, &item.CreatedAt); err != nil {
			return nil, err
		}
		messages = append(messages, item)
	}
	return messages, nil
}

func (a *app) insertMessage(ctx context.Context, conversationID, role, content string, metadata any) error {
	if metadata == nil {
		metadata = map[string]any{}
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(ctx, `INSERT INTO agent_messages (id, conversation_id, role, content, metadata) VALUES ($1,$2,$3,$4,$5)`, security.NewID(), conversationID, role, content, raw)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(ctx, `UPDATE agent_conversations SET updated_at=now(), title = CASE WHEN title = 'New chat' AND $2 <> '' THEN left($2, 80) ELSE title END WHERE id=$1`, conversationID, content)
	return err
}

func storedToChat(messages []storedMessage) []chatMessage {
	out := []chatMessage{}
	for _, message := range messages {
		if message.Role == "user" || message.Role == "assistant" {
			out = append(out, chatMessage{Role: message.Role, Content: message.Content})
		}
	}
	return out
}
