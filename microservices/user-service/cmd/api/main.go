package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"local-k8s-gitops-platform/shared/platform/config"
	"local-k8s-gitops-platform/shared/platform/db"
	"local-k8s-gitops-platform/shared/platform/httpx"
	"local-k8s-gitops-platform/shared/platform/security"
)

type app struct {
	db interface {
		Query(context.Context, string, ...any) (pgx.Rows, error)
		QueryRow(context.Context, string, ...any) pgx.Row
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}
	jwtSecret string
}

type user struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
	Role        string `json:"role"`
	TeamID      string `json:"teamId"`
}

func main() {
	ctx := context.Background()
	pool, err := db.Connect(ctx, config.String("POSTGRES_DSN", "postgres://platform:platform@localhost:5432/ticket_platform?sslmode=disable"))
	if err != nil {
		slog.Error("connect postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()
	_, _ = pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS app_users (
		id TEXT PRIMARY KEY, email TEXT NOT NULL UNIQUE, display_name TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT 'member', team_id TEXT NOT NULL, password_hash TEXT NOT NULL,
		created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
	);`)
	a := &app{db: pool, jwtSecret: config.String("JWT_SECRET", "dev-change-me")}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	secured := func(handler http.HandlerFunc) http.Handler { return security.Middleware(a.jwtSecret, handler) }
	mux.Handle("GET /users/me", secured(a.me))
	mux.Handle("GET /users", secured(a.list))
	mux.Handle("PATCH /users/{id}", secured(a.update))
	server := &http.Server{Addr: ":" + config.String("PORT", "8082"), Handler: httpx.CORS(mux), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("user-service listening", "addr", server.Addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "error", err)
	}
}

func (a *app) me(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	u, err := a.findUser(r.Context(), claims.UserID)
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("user not found"))
		return
	}
	httpx.JSON(w, http.StatusOK, u)
}

func (a *app) list(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	rows, err := a.db.Query(r.Context(), `SELECT id, email, display_name, role, team_id FROM app_users WHERE team_id=$1 ORDER BY display_name`, claims.TeamID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	users := []user{}
	for rows.Next() {
		var u user
		if err := rows.Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.TeamID); err != nil {
			httpx.Error(w, http.StatusInternalServerError, err)
			return
		}
		users = append(users, u)
	}
	httpx.JSON(w, http.StatusOK, users)
}

func (a *app) update(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	id := r.PathValue("id")
	if !security.IsAdmin(claims.Role) && claims.UserID != id {
		httpx.Error(w, http.StatusForbidden, errors.New("cannot update this user"))
		return
	}
	var req struct {
		DisplayName string `json:"displayName"`
		Role        string `json:"role"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	current, err := a.findUser(r.Context(), id)
	if err != nil || current.TeamID != claims.TeamID {
		httpx.Error(w, http.StatusNotFound, errors.New("user not found"))
		return
	}
	if req.DisplayName == "" {
		req.DisplayName = current.DisplayName
	}
	if req.Role == "" || !security.IsAdmin(claims.Role) {
		req.Role = current.Role
	}
	_, err = a.db.Exec(r.Context(), `UPDATE app_users SET display_name=$1, role=$2, updated_at=now() WHERE id=$3 AND team_id=$4`, req.DisplayName, req.Role, id, claims.TeamID)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	updated, _ := a.findUser(r.Context(), id)
	httpx.JSON(w, http.StatusOK, updated)
}

func (a *app) findUser(ctx context.Context, id string) (user, error) {
	var u user
	err := a.db.QueryRow(ctx, `SELECT id, email, display_name, role, team_id FROM app_users WHERE id=$1`, id).
		Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.TeamID)
	return u, err
}
