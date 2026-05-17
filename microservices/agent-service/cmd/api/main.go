package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"local-k8s-gitops-platform/shared/platform/config"
	"local-k8s-gitops-platform/shared/platform/db"
	"local-k8s-gitops-platform/shared/platform/httpx"
	"local-k8s-gitops-platform/shared/platform/queue"
	"local-k8s-gitops-platform/shared/platform/search"
	"local-k8s-gitops-platform/shared/platform/security"
)

type app struct {
	db            conversationStore
	qdrant        *search.Qdrant
	embedder      search.Embedder
	gemini        *geminiClient
	httpClient    *http.Client
	ticketURL     string
	mcpURL        string
	jwtSecret     string
	internalToken string
}

type ticket struct {
	ID          string    `json:"id"`
	TicketKey   string    `json:"ticketKey"`
	Category    string    `json:"category"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	Priority    string    `json:"priority"`
	Effort      int       `json:"effort"`
	AssigneeID  string    `json:"assigneeId"`
	ReporterID  string    `json:"reporterId"`
	TeamID      string    `json:"teamId"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func main() {
	ctx := context.Background()
	pool, err := db.Connect(ctx, config.String("POSTGRES_DSN", "postgres://platform:platform@localhost:5432/ticket_platform?sslmode=disable"))
	if err != nil {
		slog.Error("connect postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()
	if err := migrateConversations(ctx, pool); err != nil {
		slog.Error("migrate conversations", "error", err)
		os.Exit(1)
	}
	a := &app{
		db:            pool,
		qdrant:        search.NewQdrant(config.String("QDRANT_URL", "http://localhost:6333"), "tickets"),
		embedder:      embedderFromEnv(),
		gemini:        newGeminiClient(config.String("GEMINI_API_KEY", ""), config.String("GEMINI_AGENT_MODEL", "gemini-2.5-flash")),
		httpClient:    &http.Client{Timeout: 20 * time.Second},
		ticketURL:     config.String("TICKET_SERVICE_URL", "http://localhost:8083"),
		mcpURL:        config.String("MCP_SERVER_URL", "http://localhost:8085"),
		jwtSecret:     config.String("JWT_SECRET", "dev-change-me"),
		internalToken: config.String("INTERNAL_TOKEN", "dev-internal-token"),
	}
	if err := a.qdrant.EnsureCollection(ctx); err != nil {
		slog.Warn("qdrant collection unavailable at startup", "error", err)
	}
	if consumer, err := queue.NewConsumer(config.String("RABBITMQ_URL", "amqp://guest:guest@localhost:5672/")); err == nil {
		defer consumer.Close()
		go a.consumeTicketEvents(consumer)
	} else {
		slog.Warn("rabbitmq unavailable, indexing will require manual calls", "error", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	secured := func(handler http.HandlerFunc) http.Handler { return security.Middleware(a.jwtSecret, handler) }
	mux.Handle("POST /agent/ask", secured(a.ask))
	mux.Handle("POST /agent/stream", secured(a.stream))
	mux.Handle("GET /agent/conversations", secured(a.listConversations))
	mux.Handle("POST /agent/conversations", secured(a.createConversation))
	mux.Handle("GET /agent/conversations/{id}", secured(a.getConversation))
	mux.Handle("DELETE /agent/conversations/{id}", secured(a.deleteConversation))
	mux.Handle("DELETE /agent/conversations/{id}/messages", secured(a.clearConversation))
	mux.Handle("POST /agent/conversations/{id}/stream", secured(a.streamConversation))
	mux.Handle("POST /agent/index/{id}", secured(a.indexFromUser))
	server := &http.Server{Addr: ":" + config.String("PORT", "8084"), Handler: httpx.CORS(mux), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("agent-service listening", "addr", server.Addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func (a *app) ask(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	var req agentRequest
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" && len(req.Messages) == 0 {
		httpx.Error(w, http.StatusBadRequest, errors.New("question is required"))
		return
	}
	response, err := a.runAgent(r.Context(), r.Header.Get("Authorization"), claims.TeamID, req)
	if err != nil {
		httpx.Error(w, http.StatusBadGateway, err)
		return
	}
	httpx.JSON(w, http.StatusOK, response)
}

func (a *app) stream(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	var req agentRequest
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" && len(req.Messages) == 0 {
		httpx.Error(w, http.StatusBadRequest, errors.New("question is required"))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, http.StatusInternalServerError, errors.New("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeEvent := func(event string, payload any) {
		body, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, body)
		flusher.Flush()
	}

	writeEvent("status", map[string]string{"message": "Reading your request"})
	response, err := a.runAgentWithProgress(r.Context(), r.Header.Get("Authorization"), claims.TeamID, req, func(event agentStreamEvent) {
		writeEvent(event.Type, event.Payload)
	})
	if err != nil {
		writeEvent("error", map[string]string{"message": err.Error()})
		return
	}
	for _, chunk := range markdownChunks(response.Answer) {
		writeEvent("answer_delta", map[string]string{"text": chunk})
		time.Sleep(12 * time.Millisecond)
	}
	response.Answer = ""
	writeEvent("done", response)
}

func (a *app) streamConversation(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	conversationID := r.PathValue("id")
	if _, err := a.findConversation(r.Context(), conversationID, claims.TeamID, claims.UserID); err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("conversation not found"))
		return
	}
	var req agentRequest
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" {
		httpx.Error(w, http.StatusBadRequest, errors.New("question is required"))
		return
	}
	history, err := a.listMessages(r.Context(), conversationID, claims.TeamID, claims.UserID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	req.Messages = append(storedToChat(history), chatMessage{Role: "user", Content: req.Question})
	if err := a.insertMessage(r.Context(), conversationID, "user", req.Question, nil); err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, http.StatusInternalServerError, errors.New("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeEvent := func(event string, payload any) {
		body, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, body)
		flusher.Flush()
	}

	writeEvent("status", map[string]string{"message": "Loading conversation"})
	response, err := a.runAgentWithProgress(r.Context(), r.Header.Get("Authorization"), claims.TeamID, req, func(event agentStreamEvent) {
		writeEvent(event.Type, event.Payload)
	})
	if err != nil {
		writeEvent("error", map[string]string{"message": err.Error()})
		return
	}
	answer := response.Answer
	for _, chunk := range markdownChunks(answer) {
		writeEvent("answer_delta", map[string]string{"text": chunk})
		time.Sleep(12 * time.Millisecond)
	}
	metadata := map[string]any{"toolCalls": response.ToolCalls, "sources": response.Sources, "results": response.Results, "mode": response.Mode}
	if err := a.insertMessage(r.Context(), conversationID, "assistant", answer, metadata); err != nil {
		writeEvent("error", map[string]string{"message": err.Error()})
		return
	}
	response.Answer = ""
	writeEvent("done", response)
}

func (a *app) indexFromUser(w http.ResponseWriter, r *http.Request) {
	t, err := a.fetchTicketAsUser(r.Context(), r.PathValue("id"), r.Header.Get("Authorization"))
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("ticket not found or not visible"))
		return
	}
	if err := a.indexTicket(r.Context(), t); err != nil {
		httpx.Error(w, http.StatusBadGateway, err)
		return
	}
	httpx.JSON(w, http.StatusAccepted, map[string]string{"status": "indexed", "ticketId": t.ID})
}

func (a *app) consumeTicketEvents(consumer *queue.Consumer) {
	deliveries, err := consumer.ConsumeTicketEvents()
	if err != nil {
		slog.Warn("consume ticket events", "error", err)
		return
	}
	for delivery := range deliveries {
		var event struct {
			TicketID string `json:"ticketId"`
		}
		if err := json.Unmarshal(delivery.Body, &event); err != nil || event.TicketID == "" {
			_ = delivery.Nack(false, false)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		t, err := a.fetchTicketInternal(ctx, event.TicketID)
		if err == nil {
			err = a.indexTicket(ctx, t)
		}
		cancel()
		if err != nil {
			slog.Warn("index ticket event", "ticketId", event.TicketID, "error", err)
			_ = delivery.Nack(false, true)
			continue
		}
		_ = delivery.Ack(false)
	}
}

func (a *app) indexTicket(ctx context.Context, t ticket) error {
	text := strings.Join([]string{t.Title, t.Description, t.Status, t.Priority, t.AssigneeID}, " ")
	vector, err := a.embedder.Document(ctx, t.Title, text)
	if err != nil {
		return err
	}
	return a.qdrant.Upsert(ctx, t.ID, vector, map[string]any{
		"ticket_id":  t.ID,
		"ticket_key": t.TicketKey,
		"category":   t.Category,
		"team_id":    t.TeamID,
		"title":      t.Title,
		"status":     t.Status,
		"priority":   t.Priority,
		"updatedAt":  t.UpdatedAt,
	})
}

func ticketLabel(t ticket) string {
	if t.TicketKey != "" {
		return t.TicketKey
	}
	return t.ID
}

func embedderFromEnv() search.Embedder {
	key := config.String("GEMINI_API_KEY", "")
	if key == "" {
		slog.Warn("GEMINI_API_KEY not set, using local deterministic embeddings")
		return search.LocalEmbedder{}
	}
	return search.NewGeminiEmbedder(key, config.String("GEMINI_EMBEDDING_MODEL", "gemini-embedding-001"))
}

func (a *app) fetchTicketAsUser(ctx context.Context, id, bearer string) (ticket, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.ticketURL+"/tickets/"+id, nil)
	if err != nil {
		return ticket{}, err
	}
	req.Header.Set("Authorization", bearer)
	return a.doTicket(req)
}

func (a *app) fetchTicketInternal(ctx context.Context, id string) (ticket, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.ticketURL+"/internal/tickets/"+id, bytes.NewReader(nil))
	if err != nil {
		return ticket{}, err
	}
	req.Header.Set("X-Internal-Token", a.internalToken)
	return a.doTicket(req)
}

func (a *app) doTicket(req *http.Request) (ticket, error) {
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return ticket{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return ticket{}, fmt.Errorf("ticket service returned %s", resp.Status)
	}
	var t ticket
	return t, json.NewDecoder(resp.Body).Decode(&t)
}
