package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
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
		QueryRow(context.Context, string, ...any) pgx.Row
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
	if err := migrate(ctx, pool); err != nil {
		slog.Error("migrate", "error", err)
		os.Exit(1)
	}
	a := &app{db: pool, jwtSecret: config.String("JWT_SECRET", "dev-change-me")}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /auth/register", a.register)
	mux.HandleFunc("POST /auth/login", a.login)
	mux.Handle("GET /auth/me", security.Middleware(a.jwtSecret, http.HandlerFunc(a.me)))
	server := &http.Server{Addr: ":" + config.String("PORT", "8081"), Handler: httpx.CORS(mux), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("auth-service listening", "addr", server.Addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "error", err)
	}
}

func migrate(ctx context.Context, exec interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}) error {
	_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS app_users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	display_name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'member',
	team_id TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);`)
	return err
}

func (a *app) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		DisplayName string `json:"displayName"`
		Password    string `json:"password"`
		TeamID      string `json:"teamId"`
		Role        string `json:"role"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if req.Email == "" || req.Password == "" || req.DisplayName == "" {
		httpx.Error(w, http.StatusBadRequest, errors.New("email, displayName and password are required"))
		return
	}
	if req.TeamID == "" {
		req.TeamID = security.NewID()
	}
	if req.Role == "" {
		req.Role = "admin"
	}
	hash, err := security.HashPassword(req.Password)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	u := user{ID: security.NewID(), Email: req.Email, DisplayName: req.DisplayName, Role: req.Role, TeamID: req.TeamID}
	err = a.db.QueryRow(r.Context(), `
INSERT INTO app_users (id, email, display_name, role, team_id, password_hash)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id`, u.ID, u.Email, u.DisplayName, u.Role, u.TeamID, hash).Scan(&u.ID)
	if err != nil {
		httpx.Error(w, http.StatusConflict, errors.New("user already exists or cannot be created"))
		return
	}
	token, err := security.IssueToken(a.jwtSecret, security.Claims{UserID: u.ID, Email: u.Email, Role: u.Role, TeamID: u.TeamID}, 24*time.Hour)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, map[string]any{"token": token, "user": u})
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, http.StatusBadRequest, err)
		return
	}
	var u user
	var hash string
	err := a.db.QueryRow(r.Context(), `SELECT id, email, display_name, role, team_id, password_hash FROM app_users WHERE email=$1`, strings.ToLower(req.Email)).
		Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.TeamID, &hash)
	if err != nil || !security.CheckPassword(hash, req.Password) {
		httpx.Error(w, http.StatusUnauthorized, errors.New("invalid credentials"))
		return
	}
	token, err := security.IssueToken(a.jwtSecret, security.Claims{UserID: u.ID, Email: u.Email, Role: u.Role, TeamID: u.TeamID}, 24*time.Hour)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"token": token, "user": u})
}

func (a *app) me(w http.ResponseWriter, r *http.Request) {
	claims, _ := security.FromContext(r.Context())
	var u user
	err := a.db.QueryRow(r.Context(), `SELECT id, email, display_name, role, team_id FROM app_users WHERE id=$1`, claims.UserID).
		Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.TeamID)
	if err != nil {
		httpx.Error(w, http.StatusNotFound, errors.New("user not found"))
		return
	}
	httpx.JSON(w, http.StatusOK, u)
}
