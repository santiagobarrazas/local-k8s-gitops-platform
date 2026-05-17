package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type Qdrant struct {
	BaseURL    string
	Collection string
	Client     *http.Client
}

func NewQdrant(baseURL, collection string) *Qdrant {
	return &Qdrant{
		BaseURL:    baseURL,
		Collection: collection,
		Client:     &http.Client{Timeout: 10 * time.Second},
	}
}

func (q *Qdrant) EnsureCollection(ctx context.Context) error {
	payload := map[string]any{
		"vectors": map[string]any{"size": VectorSize, "distance": "Cosine"},
	}
	return q.do(ctx, http.MethodPut, fmt.Sprintf("/collections/%s", q.Collection), payload, nil)
}

func (q *Qdrant) Upsert(ctx context.Context, id string, vector []float32, payload map[string]any) error {
	body := map[string]any{
		"points": []map[string]any{{
			"id":      id,
			"vector":  vector,
			"payload": payload,
		}},
	}
	return q.do(ctx, http.MethodPut, fmt.Sprintf("/collections/%s/points?wait=true", q.Collection), body, nil)
}

type SearchHit struct {
	ID      string         `json:"id"`
	Score   float64        `json:"score"`
	Payload map[string]any `json:"payload"`
}

func (q *Qdrant) Search(ctx context.Context, vector []float32, teamID string, limit int) ([]SearchHit, error) {
	body := map[string]any{
		"vector":       vector,
		"limit":        limit,
		"with_payload": true,
		"filter": map[string]any{
			"must": []map[string]any{{
				"key":   "team_id",
				"match": map[string]any{"value": teamID},
			}},
		},
	}
	var response struct {
		Result []SearchHit `json:"result"`
	}
	if err := q.do(ctx, http.MethodPost, fmt.Sprintf("/collections/%s/points/search", q.Collection), body, &response); err != nil {
		return nil, err
	}
	return response.Result, nil
}

func (q *Qdrant) do(ctx context.Context, method, path string, payload any, dst any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, q.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := q.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("qdrant returned %s", resp.Status)
	}
	if dst != nil {
		return json.NewDecoder(resp.Body).Decode(dst)
	}
	return nil
}
