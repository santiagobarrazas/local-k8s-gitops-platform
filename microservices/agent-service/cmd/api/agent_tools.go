package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type chatMessage struct {
	Role     string          `json:"role"`
	Content  string          `json:"content"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type agentRequest struct {
	Question string        `json:"question"`
	Messages []chatMessage `json:"messages"`
	Limit    int           `json:"limit"`
}

type agentToolCall struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type agentResponse struct {
	Answer    string           `json:"answer"`
	Results   []map[string]any `json:"results"`
	ToolCalls []agentToolCall  `json:"toolCalls"`
	Sources   []sourceRef      `json:"sources"`
	Mode      string           `json:"mode"`
}

type agentStreamEvent struct {
	Type    string
	Payload any
}

type mcpCallRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type mcpCallResponse struct {
	Result any `json:"result"`
	Error  any `json:"error"`
}

func (a *app) runAgent(ctx context.Context, bearer string, claimsTeamID string, req agentRequest) (agentResponse, error) {
	return a.runAgentWithProgress(ctx, bearer, claimsTeamID, req, nil)
}

func (a *app) runAgentWithProgress(ctx context.Context, bearer string, claimsTeamID string, req agentRequest, emit func(agentStreamEvent)) (agentResponse, error) {
	if req.Limit <= 0 || req.Limit > 10 {
		req.Limit = 5
	}
	if !a.gemini.configured() {
		emitAgentEvent(emit, "status", map[string]string{"message": "Gemini is not configured, using local fallback"})
		return a.localAgentFallback(ctx, bearer, claimsTeamID, req)
	}

	contents := contentsFromMessages(req.Messages, req.Question)
	system := a.agentSystemPrompt()
	tools := []geminiTool{{FunctionDeclarations: agentFunctionDeclarations()}}
	trace := []agentToolCall{}
	results := []map[string]any{}
	sources := []sourceRef{}

	for step := 0; step < 6; step++ {
		emitAgentEvent(emit, "status", map[string]string{"message": fmt.Sprintf("Thinking through step %d", step+1)})
		resp, err := a.gemini.generate(ctx, contents, tools, system)
		if err != nil {
			return agentResponse{}, err
		}
		calls := functionCallsFromGemini(resp)
		if len(calls) == 0 {
			answer := strings.TrimSpace(textFromGemini(resp))
			if answer == "" {
				answer = "I could not produce an answer from the available context."
			}
			return agentResponse{Answer: answer, Results: results, ToolCalls: trace, Sources: sources, Mode: "gemini-2.5-flash-agent"}, nil
		}

		if len(resp.Candidates) > 0 {
			contents = append(contents, resp.Candidates[0].Content)
		}
		responseParts := []geminiPart{}
		for _, call := range calls {
			emitAgentEvent(emit, "tool_start", agentToolCall{Name: call.Name, Status: "running", Detail: summarizeArgs(call.Args)})
			result, toolResults, toolSources, err := a.executeAgentTool(ctx, bearer, claimsTeamID, call.Name, call.Args)
			status := "ok"
			detail := call.Name
			if err != nil {
				status = "error"
				result = map[string]any{"error": err.Error()}
				detail = err.Error()
			}
			trace = append(trace, agentToolCall{Name: call.Name, Status: status, Detail: detail})
			emitAgentEvent(emit, "tool_done", agentToolCall{Name: call.Name, Status: status, Detail: detail})
			results = append(results, toolResults...)
			sources = appendSources(sources, toolSources)
			responseParts = append(responseParts, geminiPart{FunctionResponse: &geminiFunctionResponse{
				ID:       call.ID,
				Name:     call.Name,
				Response: map[string]any{"result": result},
			}})
		}
		contents = append(contents, geminiContent{Role: "user", Parts: responseParts})
	}

	return agentResponse{
		Answer:    "I reached the tool-iteration limit before finishing. Narrow the request or ask me to continue.",
		Results:   results,
		ToolCalls: trace,
		Sources:   sources,
		Mode:      "gemini-2.5-flash-agent",
	}, nil
}

func emitAgentEvent(emit func(agentStreamEvent), eventType string, payload any) {
	if emit == nil {
		return
	}
	emit(agentStreamEvent{Type: eventType, Payload: payload})
}

func contentsFromMessages(messages []chatMessage, question string) []geminiContent {
	contents := []geminiContent{}
	for _, message := range messages {
		text := strings.TrimSpace(message.Content)
		if text == "" {
			continue
		}
		role := "user"
		if message.Role == "assistant" || message.Role == "model" {
			role = "model"
		}
		contents = append(contents, geminiContent{Role: role, Parts: []geminiPart{{Text: text}}})
	}
	if strings.TrimSpace(question) != "" {
		contents = append(contents, geminiContent{Role: "user", Parts: []geminiPart{{Text: question}}})
	}
	return contents
}

func (a *app) agentSystemPrompt() string {
	return `You are TicketOps Agent, a senior engineering operations assistant inside a ticket platform.
Be conversational, clear, and useful. Explain tradeoffs and next steps when asked.
You have tools. Use ticket RAG for historical workspace knowledge. Use MCP tools for current backend state and actions. Use web_research for public/current internet facts.
Never claim an action happened unless a tool result confirms it. If a user asks to assign or mutate a ticket and you need a user id, call mcp_team_list first.
Respect the user's permissions. If tools return empty or forbidden results, explain that you could not access the data instead of inventing it.
Prefer ticket keys like INFRA-101 in user-facing answers.`
}

func (a *app) executeAgentTool(ctx context.Context, bearer, teamID, name string, args map[string]any) (any, []map[string]any, []sourceRef, error) {
	switch name {
	case "rag_search_tickets":
		query, _ := args["query"].(string)
		limit := intFromArgs(args, "limit", 5)
		result, rows, err := a.ragSearch(ctx, bearer, teamID, query, limit)
		return result, rows, nil, err
	case "web_research":
		question, _ := args["question"].(string)
		result, err := a.gemini.research(ctx, question)
		if err != nil {
			return nil, nil, nil, err
		}
		sources, _ := result["sources"].([]sourceRef)
		return result, nil, sources, nil
	case "mcp_ticket_search":
		result, err := a.callMCP(ctx, bearer, "ticket.search", args)
		return result, ticketsFromAny(result), nil, err
	case "mcp_ticket_get":
		result, err := a.callMCP(ctx, bearer, "ticket.get", args)
		return result, ticketsFromAny(result), nil, err
	case "mcp_ticket_create":
		result, err := a.callMCP(ctx, bearer, "ticket.create", args)
		return result, ticketsFromAny(result), nil, err
	case "mcp_ticket_update":
		result, err := a.callMCP(ctx, bearer, "ticket.update", args)
		return result, ticketsFromAny(result), nil, err
	case "mcp_ticket_transition":
		result, err := a.callMCP(ctx, bearer, "ticket.transition", args)
		return result, ticketsFromAny(result), nil, err
	case "mcp_team_list":
		result, err := a.callMCP(ctx, bearer, "team.list", args)
		return result, nil, nil, err
	case "mcp_auth_me":
		result, err := a.callMCP(ctx, bearer, "auth.me", args)
		return result, nil, nil, err
	default:
		return nil, nil, nil, fmt.Errorf("unknown agent tool %s", name)
	}
}

func (a *app) ragSearch(ctx context.Context, bearer, teamID, query string, limit int) (any, []map[string]any, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil, fmt.Errorf("query is required")
	}
	if limit <= 0 || limit > 10 {
		limit = 5
	}
	vector, err := a.embedder.Query(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	hits, err := a.qdrant.Search(ctx, vector, teamID, limit)
	if err != nil {
		return nil, nil, err
	}
	rows := []map[string]any{}
	for _, hit := range hits {
		ticketID := hit.ID
		if value, ok := hit.Payload["ticket_id"].(string); ok && value != "" {
			ticketID = value
		}
		t, err := a.fetchTicketAsUser(ctx, ticketID, bearer)
		if err != nil {
			continue
		}
		rows = append(rows, map[string]any{"score": hit.Score, "ticket": t})
	}
	return map[string]any{"query": query, "matches": rows}, rows, nil
}

func (a *app) callMCP(ctx context.Context, bearer, name string, args map[string]any) (any, error) {
	payload := mcpCallRequest{
		JSONRPC: "2.0",
		ID:      fmt.Sprintf("agent-%d", time.Now().UnixNano()),
		Method:  "tools/call",
		Params:  map[string]any{"name": name, "arguments": args},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.mcpURL+"/mcp", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", bearer)
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp returned %s: %s", resp.Status, string(raw))
	}
	var rpc mcpCallResponse
	if err := json.Unmarshal(raw, &rpc); err != nil {
		return nil, err
	}
	if rpc.Error != nil {
		return nil, fmt.Errorf("mcp tool error: %v", rpc.Error)
	}
	return rpc.Result, nil
}

func (a *app) localAgentFallback(ctx context.Context, bearer, teamID string, req agentRequest) (agentResponse, error) {
	query := req.Question
	if query == "" && len(req.Messages) > 0 {
		query = req.Messages[len(req.Messages)-1].Content
	}
	_, rows, err := a.ragSearch(ctx, bearer, teamID, query, req.Limit)
	if err != nil {
		return agentResponse{Answer: "Gemini is not configured, and ticket RAG is unavailable. Configure GEMINI_API_KEY to enable the full agent.", Mode: "local-fallback"}, nil
	}
	if len(rows) == 0 {
		return agentResponse{Answer: "Gemini is not configured. I searched indexed tickets locally and found no close matches.", Results: rows, Mode: "local-fallback"}, nil
	}
	firstTicket, _ := rows[0]["ticket"].(ticket)
	return agentResponse{
		Answer:  fmt.Sprintf("Gemini is not configured. The closest indexed ticket I found is %s: %s.", ticketLabel(firstTicket), firstTicket.Title),
		Results: rows,
		Mode:    "local-fallback",
	}, nil
}

func intFromArgs(args map[string]any, key string, fallback int) int {
	value, ok := args[key]
	if !ok {
		return fallback
	}
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	default:
		return fallback
	}
}

func appendSources(existing []sourceRef, incoming []sourceRef) []sourceRef {
	seen := map[string]bool{}
	for _, source := range existing {
		seen[source.URL] = true
	}
	for _, source := range incoming {
		if source.URL == "" || seen[source.URL] {
			continue
		}
		existing = append(existing, source)
		seen[source.URL] = true
	}
	return existing
}

func ticketsFromAny(value any) []map[string]any {
	switch typed := value.(type) {
	case []any:
		rows := []map[string]any{}
		for _, item := range typed {
			if obj, ok := item.(map[string]any); ok {
				rows = append(rows, map[string]any{"ticket": obj})
			}
		}
		return rows
	case map[string]any:
		return []map[string]any{{"ticket": typed}}
	default:
		return nil
	}
}

func summarizeArgs(args map[string]any) string {
	raw, err := json.Marshal(args)
	if err != nil {
		return "running"
	}
	text := string(raw)
	if len(text) > 140 {
		return text[:137] + "..."
	}
	return text
}

func markdownChunks(text string) []string {
	if text == "" {
		return nil
	}
	chunks := []string{}
	runes := []rune(text)
	for start := 0; start < len(runes); start += 18 {
		end := start + 18
		if end > len(runes) {
			end = len(runes)
		}
		chunks = append(chunks, string(runes[start:end]))
	}
	return chunks
}
