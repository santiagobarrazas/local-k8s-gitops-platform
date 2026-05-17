package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

const VectorSize = 64

type Embedder interface {
	Document(ctx context.Context, title string, text string) ([]float32, error)
	Query(ctx context.Context, text string) ([]float32, error)
}

type LocalEmbedder struct{}

func (LocalEmbedder) Document(_ context.Context, title string, text string) ([]float32, error) {
	return Embed(title + " " + text), nil
}

func (LocalEmbedder) Query(_ context.Context, text string) ([]float32, error) {
	return Embed(text), nil
}

type GeminiEmbedder struct {
	APIKey string
	Model  string
	Client *http.Client
}

func NewGeminiEmbedder(apiKey, model string) *GeminiEmbedder {
	if model == "" {
		model = "gemini-embedding-001"
	}
	return &GeminiEmbedder{APIKey: apiKey, Model: model, Client: &http.Client{Timeout: 15 * time.Second}}
}

func (g *GeminiEmbedder) Document(ctx context.Context, title string, text string) ([]float32, error) {
	return g.embed(ctx, text, "RETRIEVAL_DOCUMENT", title)
}

func (g *GeminiEmbedder) Query(ctx context.Context, text string) ([]float32, error) {
	return g.embed(ctx, text, "RETRIEVAL_QUERY", "")
}

func (g *GeminiEmbedder) embed(ctx context.Context, text, taskType, title string) ([]float32, error) {
	if g.APIKey == "" {
		return nil, fmt.Errorf("missing gemini api key")
	}
	modelPath := "models/" + strings.TrimPrefix(g.Model, "models/")
	payload := map[string]any{
		"model":                modelPath,
		"taskType":             taskType,
		"outputDimensionality": VectorSize,
		"content": map[string]any{
			"parts": []map[string]string{{"text": text}},
		},
	}
	if title != "" {
		payload["title"] = title
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/"+modelPath+":embedContent", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", g.APIKey)
	resp, err := g.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("gemini embedding returned %s", resp.Status)
	}
	var out struct {
		Embedding struct {
			Values []float32 `json:"values"`
		} `json:"embedding"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Embedding.Values) != VectorSize {
		return nil, fmt.Errorf("gemini returned %d dimensions, expected %d", len(out.Embedding.Values), VectorSize)
	}
	return out.Embedding.Values, nil
}

func Embed(text string) []float32 {
	vector := make([]float32, VectorSize)
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 {
		words = []string{text}
	}
	for _, word := range words {
		sum := sha256.Sum256([]byte(word))
		for i, b := range sum {
			index := i % VectorSize
			sign := float32(1)
			if b%2 == 0 {
				sign = -1
			}
			vector[index] += sign * float32(b) / 255
		}
	}
	var norm float64
	for _, value := range vector {
		norm += float64(value * value)
	}
	if norm == 0 {
		return vector
	}
	scale := float32(math.Sqrt(norm))
	for i := range vector {
		vector[i] = vector[i] / scale
	}
	return vector
}
