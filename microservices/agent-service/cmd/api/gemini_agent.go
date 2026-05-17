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

type geminiClient struct {
	apiKey string
	model  string
	client *http.Client
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
}

type geminiFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type geminiFunctionResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type geminiTool struct {
	FunctionDeclarations []geminiFunctionDeclaration `json:"functionDeclarations,omitempty"`
	GoogleSearch         *struct{}                   `json:"google_search,omitempty"`
}

type geminiFunctionDeclaration struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type geminiRequest struct {
	SystemInstruction *geminiContent  `json:"system_instruction,omitempty"`
	Contents          []geminiContent `json:"contents"`
	Tools             []geminiTool    `json:"tools,omitempty"`
	GenerationConfig  map[string]any  `json:"generationConfig,omitempty"`
}

type geminiResponse struct {
	Candidates []struct {
		Content           geminiContent      `json:"content"`
		GroundingMetadata *groundingMetadata `json:"groundingMetadata,omitempty"`
	} `json:"candidates"`
}

type groundingMetadata struct {
	WebSearchQueries []string `json:"webSearchQueries,omitempty"`
	GroundingChunks  []struct {
		Web struct {
			URI   string `json:"uri"`
			Title string `json:"title"`
		} `json:"web"`
	} `json:"groundingChunks,omitempty"`
}

type sourceRef struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

func newGeminiClient(apiKey, model string) *geminiClient {
	if model == "" {
		model = "gemini-2.5-flash"
	}
	return &geminiClient{apiKey: apiKey, model: model, client: &http.Client{Timeout: 45 * time.Second}}
}

func (g *geminiClient) configured() bool {
	return strings.TrimSpace(g.apiKey) != ""
}

func (g *geminiClient) generate(ctx context.Context, contents []geminiContent, tools []geminiTool, system string) (geminiResponse, error) {
	reqBody := geminiRequest{
		Contents: contents,
		Tools:    tools,
		GenerationConfig: map[string]any{
			"temperature":     0.35,
			"topP":            0.9,
			"maxOutputTokens": 4096,
		},
	}
	if system != "" {
		reqBody.SystemInstruction = &geminiContent{Parts: []geminiPart{{Text: system}}}
	}
	return g.do(ctx, g.model, reqBody)
}

func (g *geminiClient) research(ctx context.Context, question string) (map[string]any, error) {
	body := geminiRequest{
		Contents: []geminiContent{{Role: "user", Parts: []geminiPart{{Text: question}}}},
		Tools:    []geminiTool{{GoogleSearch: &struct{}{}}},
		GenerationConfig: map[string]any{
			"temperature":     0.2,
			"maxOutputTokens": 2048,
		},
	}
	resp, err := g.do(ctx, g.model, body)
	if err != nil {
		return nil, err
	}
	answer := textFromGemini(resp)
	sources := sourcesFromGemini(resp)
	return map[string]any{"answer": answer, "sources": sources}, nil
}

func (g *geminiClient) do(ctx context.Context, model string, body geminiRequest) (geminiResponse, error) {
	if !g.configured() {
		return geminiResponse{}, fmt.Errorf("GEMINI_API_KEY is not configured")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return geminiResponse{}, err
	}
	model = strings.TrimPrefix(model, "models/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/models/"+model+":generateContent", bytes.NewReader(raw))
	if err != nil {
		return geminiResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", g.apiKey)
	httpResp, err := g.client.Do(req)
	if err != nil {
		return geminiResponse{}, err
	}
	defer httpResp.Body.Close()
	respBody, _ := io.ReadAll(httpResp.Body)
	if httpResp.StatusCode >= 300 {
		return geminiResponse{}, fmt.Errorf("gemini returned %s: %s", httpResp.Status, string(respBody))
	}
	var out geminiResponse
	return out, json.Unmarshal(respBody, &out)
}

func textFromGemini(resp geminiResponse) string {
	var builder strings.Builder
	if len(resp.Candidates) == 0 {
		return ""
	}
	for _, part := range resp.Candidates[0].Content.Parts {
		if part.Text != "" {
			if builder.Len() > 0 {
				builder.WriteString("\n")
			}
			builder.WriteString(part.Text)
		}
	}
	return builder.String()
}

func functionCallsFromGemini(resp geminiResponse) []geminiFunctionCall {
	if len(resp.Candidates) == 0 {
		return nil
	}
	calls := []geminiFunctionCall{}
	for _, part := range resp.Candidates[0].Content.Parts {
		if part.FunctionCall != nil {
			calls = append(calls, *part.FunctionCall)
		}
	}
	return calls
}

func sourcesFromGemini(resp geminiResponse) []sourceRef {
	if len(resp.Candidates) == 0 || resp.Candidates[0].GroundingMetadata == nil {
		return nil
	}
	seen := map[string]bool{}
	sources := []sourceRef{}
	for _, chunk := range resp.Candidates[0].GroundingMetadata.GroundingChunks {
		if chunk.Web.URI == "" || seen[chunk.Web.URI] {
			continue
		}
		seen[chunk.Web.URI] = true
		title := chunk.Web.Title
		if title == "" {
			title = chunk.Web.URI
		}
		sources = append(sources, sourceRef{Title: title, URL: chunk.Web.URI})
	}
	return sources
}

func agentFunctionDeclarations() []geminiFunctionDeclaration {
	return []geminiFunctionDeclaration{
		fnDecl("rag_search_tickets", "Semantic search over indexed tickets. Use for questions about past work, incidents, decisions, drift, bugs, fixes, or ticket history.", props(map[string]any{"query": strParam("Natural-language search query."), "limit": numParam("Maximum results, default 5.")}), "query"),
		fnDecl("web_research", "Research current public information on the internet with Google Search grounding. Use for external facts, recent changes, docs, technologies, or anything outside workspace tickets.", props(map[string]any{"question": strParam("Research question.")}), "question"),
		fnDecl("mcp_ticket_search", "List visible tickets through the MCP/backend permission boundary.", props(map[string]any{"query": strParam("Optional text query."), "status": strParam("Optional status: backlog, to_do, in_progress, in_review, done.")})),
		fnDecl("mcp_ticket_get", "Get one visible ticket by UUID or key like INFRA-101.", props(map[string]any{"id": strParam("Ticket UUID or key.")}), "id"),
		fnDecl("mcp_ticket_create", "Create a ticket. Only call when the user clearly asks to create work.", props(map[string]any{"category": enumParam("Ticket category.", []string{"INFRA", "BACKEND", "FRONTEND", "AGENT", "OPS"}), "title": strParam("Ticket title."), "description": strParam("Ticket description."), "priority": enumParam("Priority.", []string{"low", "medium", "high", "urgent"}), "effort": numParam("Effort points."), "assigneeId": strParam("Optional assignee user id.")}), "title"),
		fnDecl("mcp_ticket_update", "Update visible ticket fields. Use for assignment changes, priority, effort, title or description edits.", props(map[string]any{"id": strParam("Ticket UUID or key."), "title": strParam("Optional title."), "description": strParam("Optional description."), "priority": enumParam("Optional priority.", []string{"low", "medium", "high", "urgent"}), "effort": numParam("Optional effort points."), "assigneeId": strParam("Optional assignee user id, empty string unassigns.")}), "id"),
		fnDecl("mcp_ticket_transition", "Move a ticket to another workflow state.", props(map[string]any{"id": strParam("Ticket UUID or key."), "status": enumParam("Target status.", []string{"backlog", "to_do", "in_progress", "in_review", "done"})}), "id", "status"),
		fnDecl("mcp_team_list", "List team members to resolve names to user IDs before assigning tickets.", props(map[string]any{})),
		fnDecl("mcp_auth_me", "Inspect the current authenticated user and permissions.", props(map[string]any{})),
	}
}

func fnDecl(name, description string, parameters map[string]any, required ...string) geminiFunctionDeclaration {
	if len(required) > 0 {
		parameters["required"] = required
	}
	return geminiFunctionDeclaration{Name: name, Description: description, Parameters: parameters}
}

func props(properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": properties}
}

func strParam(description string) map[string]string {
	return map[string]string{"type": "string", "description": description}
}

func numParam(description string) map[string]string {
	return map[string]string{"type": "number", "description": description}
}

func enumParam(description string, values []string) map[string]any {
	return map[string]any{"type": "string", "description": description, "enum": values}
}
