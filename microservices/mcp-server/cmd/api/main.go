package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"time"

	"local-k8s-gitops-platform/shared/platform/config"
	"local-k8s-gitops-platform/shared/platform/httpx"
)

type app struct {
	authURL   string
	ticketURL string
	agentURL  string
	client    *http.Client
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id,omitempty"`
	Result  any    `json:"result,omitempty"`
	Error   any    `json:"error,omitempty"`
}

func main() {
	a := &app{
		authURL:   config.String("AUTH_SERVICE_URL", "http://localhost:8081"),
		ticketURL: config.String("TICKET_SERVICE_URL", "http://localhost:8083"),
		agentURL:  config.String("AGENT_SERVICE_URL", "http://localhost:8084"),
		client:    &http.Client{Timeout: 12 * time.Second},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /mcp", a.handleRPC)
	server := &http.Server{Addr: ":" + config.String("PORT", "8085"), Handler: httpx.CORS(mux), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("mcp-server listening", "addr", server.Addr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func (a *app) handleRPC(w http.ResponseWriter, r *http.Request) {
	var req rpcRequest
	if err := httpx.Decode(r, &req); err != nil {
		httpx.JSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: err.Error()})
		return
	}
	result, err := a.dispatch(r.Context(), r.Header.Get("Authorization"), req)
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
	if err != nil {
		resp.Result = nil
		resp.Error = map[string]any{"code": -32000, "message": err.Error()}
	}
	httpx.JSON(w, http.StatusOK, resp)
}

func (a *app) dispatch(ctx context.Context, bearer string, req rpcRequest) (any, error) {
	switch req.Method {
	case "tools/list":
		return map[string]any{"tools": []map[string]any{
			{"name": "auth.me", "description": "Return the authenticated user's id, role, team and email.", "inputSchema": objectSchema(map[string]any{})},
			{"name": "team.list", "description": "List members in the authenticated user's team.", "inputSchema": objectSchema(map[string]any{})},
			{"name": "ticket.search", "description": "Search visible tickets by status and/or text through the ticket API.", "inputSchema": objectSchema(map[string]any{"status": stringSchema("Optional workflow status."), "query": stringSchema("Optional text query.")})},
			{"name": "ticket.get", "description": "Get one ticket by UUID or human key only if the current user can access it.", "inputSchema": objectSchema(map[string]any{"id": stringSchema("Ticket UUID or key like INFRA-101.")})},
			{"name": "ticket.create", "description": "Create a ticket for the current user's team.", "inputSchema": objectSchema(map[string]any{"category": stringSchema("INFRA, BACKEND, FRONTEND, AGENT or OPS."), "title": stringSchema("Ticket title."), "description": stringSchema("Ticket description."), "priority": stringSchema("low, medium, high or urgent."), "effort": numberSchema("Effort points."), "assigneeId": stringSchema("Optional user id.")})},
			{"name": "ticket.update", "description": "Update title, description, priority, effort or assignee for a visible ticket.", "inputSchema": objectSchema(map[string]any{"id": stringSchema("Ticket UUID or key."), "title": stringSchema("Optional title."), "description": stringSchema("Optional description."), "priority": stringSchema("Optional priority."), "effort": numberSchema("Optional effort points."), "assigneeId": stringSchema("Optional assignee user id.")})},
			{"name": "ticket.transition", "description": "Move a visible ticket across backlog, to_do, in_progress, in_review, done.", "inputSchema": objectSchema(map[string]any{"id": stringSchema("Ticket UUID or key."), "status": stringSchema("Target workflow status.")})},
			{"name": "agent.ask", "description": "Ask the agent a natural-language question. External MCP clients can use this; the agent itself should not call it.", "inputSchema": objectSchema(map[string]any{"question": stringSchema("Question to ask the agent.")})},
		}}, nil
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		if err := a.requireIdentity(ctx, bearer); err != nil {
			return nil, err
		}
		return a.callTool(ctx, bearer, params.Name, params.Arguments)
	default:
		return nil, fmt.Errorf("unsupported method %s", req.Method)
	}
}

func (a *app) callTool(ctx context.Context, bearer, name string, args json.RawMessage) (any, error) {
	switch name {
	case "ticket.search":
		var in struct {
			Status string `json:"status"`
			Query  string `json:"query"`
		}
		_ = json.Unmarshal(args, &in)
		values := url.Values{}
		if in.Status != "" {
			values.Set("status", in.Status)
		}
		if in.Query != "" {
			values.Set("q", in.Query)
		}
		path := "/tickets"
		if encoded := values.Encode(); encoded != "" {
			path += "?" + encoded
		}
		return a.forward(ctx, http.MethodGet, a.ticketURL+path, bearer, nil)
	case "auth.me":
		return a.forward(ctx, http.MethodGet, a.authURL+"/auth/me", bearer, nil)
	case "team.list":
		return a.forward(ctx, http.MethodGet, a.userURL()+"/users", bearer, nil)
	case "ticket.get":
		var in struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(args, &in)
		return a.forward(ctx, http.MethodGet, a.ticketURL+"/tickets/"+in.ID, bearer, nil)
	case "ticket.create":
		return a.forward(ctx, http.MethodPost, a.ticketURL+"/tickets", bearer, args)
	case "ticket.update":
		var in map[string]any
		_ = json.Unmarshal(args, &in)
		id, _ := in["id"].(string)
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		delete(in, "id")
		body, _ := json.Marshal(in)
		return a.forward(ctx, http.MethodPatch, a.ticketURL+"/tickets/"+url.PathEscape(id), bearer, body)
	case "ticket.transition":
		var in struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		_ = json.Unmarshal(args, &in)
		body, _ := json.Marshal(map[string]string{"status": in.Status})
		return a.forward(ctx, http.MethodPost, a.ticketURL+"/tickets/"+url.PathEscape(in.ID)+"/transition", bearer, body)
	case "agent.ask":
		return a.forward(ctx, http.MethodPost, a.agentURL+"/agent/ask", bearer, args)
	default:
		return nil, fmt.Errorf("unknown tool %s", name)
	}
}

func (a *app) userURL() string {
	return config.String("USER_SERVICE_URL", "http://localhost:8082")
}

func objectSchema(properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": properties}
}

func stringSchema(description string) map[string]string {
	return map[string]string{"type": "string", "description": description}
}

func numberSchema(description string) map[string]string {
	return map[string]string{"type": "number", "description": description}
}

func (a *app) requireIdentity(ctx context.Context, bearer string) error {
	_, err := a.forward(ctx, http.MethodGet, a.authURL+"/auth/me", bearer, nil)
	return err
}

func (a *app) forward(ctx context.Context, method, url, bearer string, body []byte) (any, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", bearer)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("backend returned %s: %s", resp.Status, string(raw))
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return string(raw), nil
	}
	return out, nil
}
