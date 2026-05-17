package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"local-k8s-gitops-platform/shared/platform/cache"
	"local-k8s-gitops-platform/shared/platform/config"
	"local-k8s-gitops-platform/shared/platform/db"
	"local-k8s-gitops-platform/shared/platform/httpx"
	"local-k8s-gitops-platform/shared/platform/queue"
	"local-k8s-gitops-platform/shared/platform/security"
)

type app struct {
	db interface {
		Query(context.Context, string, ...any) (pgx.Rows, error)
		QueryRow(context.Context, string, ...any) pgx.Row
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}
	cache         *cache.Client
	publisher     *queue.Publisher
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

var allowedStatus = map[string]bool{"backlog": true, "to_do": true, "in_progress": true, "in_review": true, "done": true}
var allowedPriority = map[string]bool{"low": true, "medium": true, "high": true, "urgent": true}

func main() {
	ctx := context.Background()
	pool, err := db.Connect(ctx, config.String("POSTGRES_DSN", "postgres://platform:platform@localhost:5432/ticket_platform?sslmode=disable"))
	if err != nil {
		slog.Error("connect postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()
	if err := migrate(ctx, pool); err != nil {
		slog.Error("migrate", "error", err)
		os.Exit(1)
	}
	var publisher *queue.Publisher
	if p, err := queue.NewPublisher(config.String("RABBITMQ_URL", "amqp://guest:guest@localhost:5672/")); err == nil {
		publisher = p
		defer publisher.Close()
	} else {
		slog.Warn("rabbitmq unavailable, continuing without async events", "error", err)
	}
	a := &app{
		db:            pool,
		cache:         cache.Connect(config.String("REDIS_ADDR", "localhost:6379")),
		publisher:     publisher,
		jwtSecret:     config.String("JWT_SECRET", "dev-change-me"),
		internalToken: config.String("INTERNAL_TOKEN", "dev-internal-token"),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	secured := func(handler http.HandlerFunc) http.Handler { return security.Middleware(a.jwtSecret, handler) }
	mux.Handle("GET /tickets", secured(a.list))
	mux.Handle("POST /tickets", secured(a.create))
	mux.Handle("GET /tickets/{id}", secured(a.get))
	mux.Handle("PATCH /tickets/{id}", secured(a.update))
	mux.Handle("POST /tickets/{id}/transition", secured(a.transition))
	mux.HandleFunc("GET /internal/tickets/{id}", a.internalGet)
	server := &http.Server{Addr: ":" + config.String("PORT", "8083"), Handler: httpx.CORS(mux), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("ticket-service listening", "addr", server.Addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "error", err)
	}
}

func migrate(ctx context.Context, exec interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}) error {
	_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS tickets (
	id TEXT PRIMARY KEY,
	ticket_key TEXT NOT NULL DEFAULT '',
	category TEXT NOT NULL DEFAULT 'BACKEND',
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'backlog',
	priority TEXT NOT NULL DEFAULT 'medium',
	effort INTEGER NOT NULL DEFAULT 1,
	assignee_id TEXT NOT NULL DEFAULT '',
	reporter_id TEXT NOT NULL,
	team_id TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS ticket_key TEXT NOT NULL DEFAULT '';
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS category TEXT NOT NULL DEFAULT 'BACKEND';
CREATE INDEX IF NOT EXISTS tickets_key_idx ON tickets(ticket_key);
CREATE INDEX IF NOT EXISTS tickets_team_status_idx ON tickets(team_id, status);
CREATE INDEX IF NOT EXISTS tickets_assignee_idx ON tickets(assignee_id);
WITH numbered AS (
	SELECT id, category, row_number() OVER (PARTITION BY team_id, category ORDER BY created_at, id) + 100 AS seq
	FROM tickets
	WHERE ticket_key = ''
)
UPDATE tickets
SET ticket_key = numbered.category || '-' || lpad(numbered.seq::text, 3, '0')
FROM numbered
WHERE tickets.id = numbered.id;
`)
	return err
}

func (a *app) list(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	status := r.URL.Query().Get("status")
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	key := fmt.Sprintf("tickets:list:v1:team:%s:role:%s:status:%s:q:%s", claims.TeamID, claims.Role, status, strings.ToLower(query))
	if cached, ok := a.cache.Get(r.Context(), key); ok {
		w.Header().Set("X-Cache", "HIT")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cached)
		return
	}
	sql := `SELECT id, ticket_key, category, title, description, status, priority, effort, assignee_id, reporter_id, team_id, created_at, updated_at
		FROM tickets WHERE team_id=$1`
	args := []any{claims.TeamID}
	if status != "" {
		args = append(args, status)
		sql += fmt.Sprintf(" AND status=$%d", len(args))
	}
	if query != "" {
		args = append(args, "%"+strings.ToLower(query)+"%")
		sql += fmt.Sprintf(" AND (lower(title) LIKE $%d OR lower(description) LIKE $%d)", len(args), len(args))
	}
	sql += " ORDER BY updated_at DESC LIMIT 100"
	rows, err := a.db.Query(r.Context(), sql, args...)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	tickets := []ticket{}
	for rows.Next() {
		t, err := scanTicket(rows)
		if err != nil {
			httpx.Error(w, http.StatusInternalServerError, err)
			return
		}
		tickets = append(tickets, t)
	}
	body, _ := json.Marshal(tickets)
	a.cache.Set(r.Context(), key, body, 20*time.Second)
	w.Header().Set("X-Cache", "MISS")
	httpx.JSON(w, http.StatusOK, tickets)
}

func (a *app) create(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	var req struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Priority    string `json:"priority"`
		Effort      int    `json:"effort"`
		AssigneeID  string `json:"assigneeId"`
		Category    string `json:"category"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		httpx.Error(w, http.StatusBadRequest, errors.New("title is required"))
		return
	}
	if req.Priority == "" {
		req.Priority = "medium"
	}
	if !allowedPriority[req.Priority] {
		httpx.Error(w, http.StatusBadRequest, errors.New("invalid priority"))
		return
	}
	if req.Effort <= 0 {
		req.Effort = 1
	}
	req.Category = normalizeCategory(req.Category)
	ticketKey, err := a.nextTicketKey(r.Context(), claims.TeamID, req.Category)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	t := ticket{ID: security.NewID(), TicketKey: ticketKey, Category: req.Category, Title: req.Title, Description: req.Description, Status: "backlog", Priority: req.Priority, Effort: req.Effort, AssigneeID: req.AssigneeID, ReporterID: claims.UserID, TeamID: claims.TeamID}
	err = a.db.QueryRow(r.Context(), `
INSERT INTO tickets (id, ticket_key, category, title, description, status, priority, effort, assignee_id, reporter_id, team_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
RETURNING created_at, updated_at`, t.ID, t.TicketKey, t.Category, t.Title, t.Description, t.Status, t.Priority, t.Effort, t.AssigneeID, t.ReporterID, t.TeamID).Scan(&t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	a.invalidateTicket(r.Context(), t.ID, t.TeamID)
	a.publish(r.Context(), "ticket.created", t)
	httpx.JSON(w, http.StatusCreated, t)
}

func (a *app) get(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	id := r.PathValue("id")
	key := fmt.Sprintf("tickets:detail:v1:%s:user:%s:role:%s", id, claims.UserID, claims.Role)
	if cached, ok := a.cache.Get(r.Context(), key); ok {
		w.Header().Set("X-Cache", "HIT")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(cached)
		return
	}
	t, err := a.findVisibleTicket(r.Context(), id, claims)
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("ticket not found"))
		return
	}
	body, _ := json.Marshal(t)
	a.cache.Set(r.Context(), key, body, 60*time.Second)
	w.Header().Set("X-Cache", "MISS")
	httpx.JSON(w, http.StatusOK, t)
}

func (a *app) update(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	id := r.PathValue("id")
	existing, err := a.findVisibleTicket(r.Context(), id, claims)
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("ticket not found"))
		return
	}
	var req struct {
		Title       string  `json:"title"`
		Description string  `json:"description"`
		Priority    string  `json:"priority"`
		Effort      int     `json:"effort"`
		AssigneeID  *string `json:"assigneeId"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	if req.Title == "" {
		req.Title = existing.Title
	}
	if req.Description == "" {
		req.Description = existing.Description
	}
	if req.Priority == "" {
		req.Priority = existing.Priority
	}
	if !allowedPriority[req.Priority] {
		httpx.Error(w, http.StatusBadRequest, errors.New("invalid priority"))
		return
	}
	if req.Effort <= 0 {
		req.Effort = existing.Effort
	}
	assigneeID := existing.AssigneeID
	if req.AssigneeID != nil {
		assigneeID = *req.AssigneeID
	}
	t, err := a.updateTicket(r.Context(), id, req.Title, req.Description, req.Priority, req.Effort, assigneeID, existing.TeamID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	a.invalidateTicket(r.Context(), t.ID, t.TeamID)
	a.publish(r.Context(), "ticket.updated", t)
	httpx.JSON(w, http.StatusOK, t)
}

func (a *app) transition(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	id := r.PathValue("id")
	existing, err := a.findVisibleTicket(r.Context(), id, claims)
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("ticket not found"))
		return
	}
	var req struct {
		Status string `json:"status"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	if !allowedStatus[req.Status] {
		httpx.Error(w, http.StatusBadRequest, errors.New("invalid status"))
		return
	}
	t, err := a.updateStatus(r.Context(), id, req.Status, existing.TeamID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	a.invalidateTicket(r.Context(), t.ID, t.TeamID)
	a.publish(r.Context(), "ticket.transitioned", t)
	httpx.JSON(w, http.StatusOK, t)
}

func (a *app) internalGet(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Internal-Token") != a.internalToken {
		httpx.Error(w, http.StatusUnauthorized, errors.New("invalid internal token"))
		return
	}
	t, err := a.findAnyTicket(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("ticket not found"))
		return
	}
	httpx.JSON(w, http.StatusOK, t)
}

func (a *app) findVisibleTicket(ctx context.Context, id string, claims *security.Claims) (ticket, error) {
	t, err := a.findAnyTicket(ctx, id)
	if err != nil {
		return ticket{}, err
	}
	if t.TeamID != claims.TeamID {
		return ticket{}, errors.New("forbidden")
	}
	return t, nil
}

func (a *app) findAnyTicket(ctx context.Context, id string) (ticket, error) {
	var t ticket
	err := a.db.QueryRow(ctx, `SELECT id, ticket_key, category, title, description, status, priority, effort, assignee_id, reporter_id, team_id, created_at, updated_at FROM tickets WHERE id=$1 OR ticket_key=$1`, id).
		Scan(&t.ID, &t.TicketKey, &t.Category, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Effort, &t.AssigneeID, &t.ReporterID, &t.TeamID, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func (a *app) updateTicket(ctx context.Context, id, title, description, priority string, effort int, assigneeID, teamID string) (ticket, error) {
	var t ticket
	err := a.db.QueryRow(ctx, `
UPDATE tickets SET title=$1, description=$2, priority=$3, effort=$4, assignee_id=$5, updated_at=now()
WHERE (id=$6 OR ticket_key=$6) AND team_id=$7
RETURNING id, ticket_key, category, title, description, status, priority, effort, assignee_id, reporter_id, team_id, created_at, updated_at`,
		title, description, priority, effort, assigneeID, id, teamID).
		Scan(&t.ID, &t.TicketKey, &t.Category, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Effort, &t.AssigneeID, &t.ReporterID, &t.TeamID, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func (a *app) updateStatus(ctx context.Context, id, status, teamID string) (ticket, error) {
	var t ticket
	err := a.db.QueryRow(ctx, `
UPDATE tickets SET status=$1, updated_at=now()
WHERE (id=$2 OR ticket_key=$2) AND team_id=$3
RETURNING id, ticket_key, category, title, description, status, priority, effort, assignee_id, reporter_id, team_id, created_at, updated_at`,
		status, id, teamID).
		Scan(&t.ID, &t.TicketKey, &t.Category, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Effort, &t.AssigneeID, &t.ReporterID, &t.TeamID, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func scanTicket(rows pgx.Rows) (ticket, error) {
	var t ticket
	err := rows.Scan(&t.ID, &t.TicketKey, &t.Category, &t.Title, &t.Description, &t.Status, &t.Priority, &t.Effort, &t.AssigneeID, &t.ReporterID, &t.TeamID, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func normalizeCategory(category string) string {
	category = strings.ToUpper(strings.TrimSpace(category))
	switch category {
	case "INFRA", "BACKEND", "FRONTEND", "AGENT", "OPS":
		return category
	default:
		return "BACKEND"
	}
}

func (a *app) nextTicketKey(ctx context.Context, teamID, category string) (string, error) {
	var count int
	err := a.db.QueryRow(ctx, `SELECT count(*) FROM tickets WHERE team_id=$1 AND category=$2`, teamID, category).Scan(&count)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%03d", category, count+101), nil
}

func (a *app) invalidateTicket(ctx context.Context, id, teamID string) {
	a.cache.DeletePattern(ctx, fmt.Sprintf("tickets:detail:v1:%s:*", id))
	a.cache.DeletePattern(ctx, fmt.Sprintf("tickets:list:v1:team:%s:*", teamID))
}

func (a *app) publish(ctx context.Context, eventType string, t ticket) {
	a.publisher.PublishJSON(ctx, eventType, map[string]any{
		"eventType":  eventType,
		"ticketId":   t.ID,
		"teamId":     t.TeamID,
		"occurredAt": time.Now().UTC(),
	})
}
