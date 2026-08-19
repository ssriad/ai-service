package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
)

const (
	defaultOpenAIChatModel  = "gpt-4o"
	defaultOpenAIEmbedModel = "text-embedding-3-small"
	openAIBase              = "https://api.openai.com/v1"
)

// OpenAI implements both Selector and Embedder against the OpenAI API.
type OpenAI struct {
	APIKey     string
	ChatModel  string
	EmbedModel string

	client *client
	cache  *Cache
	usage  *Usage
}

// NewOpenAI reads OPENAI_API_KEY. Model overrides come from
// SPIKE_OPENAI_CHAT_MODEL / SPIKE_OPENAI_EMBED_MODEL so a run can pin exact
// versions without a code change — the model identity is recorded in results.
func NewOpenAI(cache *Cache, usage *Usage) (*OpenAI, error) {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		return nil, fmt.Errorf("OPENAI_API_KEY is not set")
	}
	return &OpenAI{
		APIKey:     key,
		ChatModel:  envOr("SPIKE_OPENAI_CHAT_MODEL", defaultOpenAIChatModel),
		EmbedModel: envOr("SPIKE_OPENAI_EMBED_MODEL", defaultOpenAIEmbedModel),
		client:     newClient(usage),
		cache:      cache,
		usage:      usage,
	}, nil
}

func (o *OpenAI) Name() string { return "openai/" + o.ChatModel }

// SelectWithRep runs one selection. rep is part of the cache key so three
// repetitions are three real calls, not one cached answer replayed — otherwise
// the variance SPIKE-01 §8.3 asks for would be structurally unobservable.
func (o *OpenAI) SelectWithRep(ctx context.Context, prompt string, rep int) (string, error) {
	key := o.cache.key("openai", o.ChatModel, "t0", fmt.Sprint(rep), prompt)
	if v, ok := o.cache.get(key); ok {
		o.usage.hit()
		return v, nil
	}

	body := map[string]any{
		"model":       o.ChatModel,
		"temperature": 0,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	}
	raw, err := o.client.post(ctx, openAIBase+"/chat/completions",
		map[string]string{"authorization": "Bearer " + o.APIKey}, body)
	if err != nil {
		return "", fmt.Errorf("openai chat: %w", err)
	}

	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("openai chat decode: %w", err)
	}
	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("openai chat: no choices returned")
	}

	o.usage.addCall(resp.Usage.PromptTokens, resp.Usage.CompletionTokens)
	out := resp.Choices[0].Message.Content
	o.cache.put(key, out, o.Name())
	return out, nil
}

// Select satisfies model.Selector for single-repetition use.
func (o *OpenAI) Select(ctx context.Context, prompt string) (string, error) {
	return o.SelectWithRep(ctx, prompt, 1)
}

// EmbedName identifies the embedding model, which is recorded separately from
// the chat model because they are independent variables in the results.
func (o *OpenAI) EmbedName() string { return "openai/" + o.EmbedModel }

// Embed batches inputs. Each text is cached individually: a descriptor set
// changes one entry at a time, and per-text caching means re-indexing after an
// edit costs one call rather than the whole catalogue.
func (o *OpenAI) Embed(texts []string) ([][]float32, error) {
	ctx := context.Background()
	out := make([][]float32, len(texts))

	var pending []int
	for i, t := range texts {
		key := o.cache.key("openai-embed", o.EmbedModel, t)
		if v, ok := o.cache.get(key); ok {
			var vec []float32
			if json.Unmarshal([]byte(v), &vec) == nil {
				out[i] = vec
				o.usage.hit()
				continue
			}
		}
		pending = append(pending, i)
	}

	const batch = 96
	for start := 0; start < len(pending); start += batch {
		end := min(start+batch, len(pending))
		idx := pending[start:end]

		inputs := make([]string, len(idx))
		for k, i := range idx {
			inputs[k] = texts[i]
		}

		body := map[string]any{"model": o.EmbedModel, "input": inputs}
		raw, err := o.client.post(ctx, openAIBase+"/embeddings",
			map[string]string{"authorization": "Bearer " + o.APIKey}, body)
		if err != nil {
			return nil, fmt.Errorf("openai embed: %w", err)
		}

		var resp struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
			Usage struct {
				TotalTokens int `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("openai embed decode: %w", err)
		}
		if len(resp.Data) != len(idx) {
			return nil, fmt.Errorf("openai embed: got %d vectors for %d inputs", len(resp.Data), len(idx))
		}

		o.usage.addEmbed(resp.Usage.TotalTokens)
		for _, d := range resp.Data {
			i := idx[d.Index]
			out[i] = d.Embedding
			if b, err := json.Marshal(d.Embedding); err == nil {
				o.cache.put(o.cache.key("openai-embed", o.EmbedModel, texts[i]), string(b), o.EmbedName())
			}
		}
	}

	for i, v := range out {
		if len(v) == 0 {
			return nil, fmt.Errorf("openai embed: no vector for input %d", i)
		}
	}
	return out, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
