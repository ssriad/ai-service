package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

const (
	defaultAnthropicModel = "claude-opus-4-8"
	anthropicBase         = "https://api.anthropic.com/v1"
	anthropicVersion      = "2023-06-01"
)

// Anthropic implements Selector against the Anthropic Messages API.
//
// It deliberately does NOT implement Embedder: Anthropic offers no embedding
// endpoint. SPIKE-01 §8.3 requires two chat providers, not two embedders —
// the embedding model is a separate variable, held constant across both so
// selection differences are attributable to the selector rather than to
// different retrieval.
type Anthropic struct {
	APIKey string
	Model  string

	client *client
	cache  *Cache
	usage  *Usage
}

func NewAnthropic(cache *Cache, usage *Usage) (*Anthropic, error) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		return nil, fmt.Errorf("ANTHROPIC_API_KEY is not set")
	}
	return &Anthropic{
		APIKey: key,
		Model:  envOr("SPIKE_ANTHROPIC_MODEL", defaultAnthropicModel),
		client: newClient(usage),
		cache:  cache,
		usage:  usage,
	}, nil
}

func (a *Anthropic) Name() string { return "anthropic/" + a.Model }

func (a *Anthropic) SelectWithRep(ctx context.Context, prompt string, rep int) (string, error) {
	key := a.cache.key("anthropic", a.Model, "t0", fmt.Sprint(rep), prompt)
	if v, ok := a.cache.get(key); ok {
		a.usage.hit()
		return v, nil
	}

	body := map[string]any{
		"model":       a.Model,
		"max_tokens":  1024,
		"temperature": 0,
		"messages": []map[string]any{
			{"role": "user", "content": prompt},
		},
	}
	raw, err := a.client.post(ctx, anthropicBase+"/messages", map[string]string{
		"x-api-key":         a.APIKey,
		"anthropic-version": anthropicVersion,
	}, body)
	if err != nil {
		return "", fmt.Errorf("anthropic messages: %w", err)
	}

	var resp struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("anthropic decode: %w", err)
	}

	var sb strings.Builder
	for _, c := range resp.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	if sb.Len() == 0 {
		return "", fmt.Errorf("anthropic: empty response")
	}

	a.usage.addCall(resp.Usage.InputTokens, resp.Usage.OutputTokens)
	out := sb.String()
	a.cache.put(key, out, a.Name())
	return out, nil
}

func (a *Anthropic) Select(ctx context.Context, prompt string) (string, error) {
	return a.SelectWithRep(ctx, prompt, 1)
}
