// Package provider implements real embedding and selection against live APIs.
//
// These are deliberately NOT the platform's [15] provider adapters. The spike
// must not depend on unbuilt code, and its needs are narrower: two chat
// completions and one embedding call, with caching and spend tracking.
//
// Three properties matter more here than in ordinary API clients:
//
//   - Caching keyed per repetition. A crashed run resumes without re-spending,
//     and re-analysis is free. Repetition index is part of the key, so caching
//     never collapses the three reps into one and hides variance (SPIKE-01 §8.3).
//   - Retries that do not hide non-determinism. Only transport and rate-limit
//     failures are retried; a successful response is never re-requested.
//   - Spend tracking, so SPIKE-01 §12's estimate can be checked against reality.
package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Usage accumulates spend across a run.
type Usage struct {
	mu           sync.Mutex
	Calls        int
	CacheHits    int
	InputTokens  int
	OutputTokens int
	EmbedTokens  int
	Retries      int
}

func (u *Usage) addCall(in, out int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Calls++
	u.InputTokens += in
	u.OutputTokens += out
}

func (u *Usage) addEmbed(tokens int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Calls++
	u.EmbedTokens += tokens
}

func (u *Usage) hit()   { u.mu.Lock(); u.CacheHits++; u.mu.Unlock() }
func (u *Usage) retry() { u.mu.Lock(); u.Retries++; u.mu.Unlock() }

func (u *Usage) Report() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return fmt.Sprintf("calls=%d cache_hits=%d retries=%d input_tokens=%d output_tokens=%d embed_tokens=%d",
		u.Calls, u.CacheHits, u.Retries, u.InputTokens, u.OutputTokens, u.EmbedTokens)
}

// Cache is a content-addressed disk cache.
//
// The key includes the repetition index deliberately: without it, three
// repetitions of the same prompt would collapse to one cached response and the
// variance SPIKE-01 §8.3 asks for would be structurally unobservable.
type Cache struct {
	dir string
}

func NewCache(dir string) (*Cache, error) {
	if dir == "" {
		return &Cache{}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cache dir: %w", err)
	}
	return &Cache{dir: dir}, nil
}

func (c *Cache) key(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *Cache) get(key string) (string, bool) {
	if c.dir == "" {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(c.dir, key+".json"))
	if err != nil {
		return "", false
	}
	var v struct {
		Response string `json:"response"`
	}
	if json.Unmarshal(b, &v) != nil {
		return "", false
	}
	return v.Response, true
}

func (c *Cache) put(key, response, meta string) {
	if c.dir == "" {
		return
	}
	b, _ := json.MarshalIndent(struct {
		Response string    `json:"response"`
		Meta     string    `json:"meta"`
		Stored   time.Time `json:"stored"`
	}{response, meta, time.Now().UTC()}, "", "  ")
	_ = os.WriteFile(filepath.Join(c.dir, key+".json"), b, 0o644)
}

// client wraps HTTP with bounded retry. Retries cover transport failures,
// 429, and 5xx only — a 4xx is a request defect and retrying would waste
// spend while hiding the bug.
type client struct {
	http    *http.Client
	usage   *Usage
	maxTry  int
	baseGap time.Duration
}

func newClient(u *Usage) *client {
	return &client{
		http:    &http.Client{Timeout: 120 * time.Second},
		usage:   u,
		maxTry:  5,
		baseGap: 750 * time.Millisecond,
	}
}

func (c *client) post(ctx context.Context, url string, headers map[string]string, body any) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for attempt := 0; attempt < c.maxTry; attempt++ {
		if attempt > 0 {
			c.usage.retry()
			gap := c.baseGap * time.Duration(1<<uint(attempt-1))
			jitter := time.Duration(rand.Int63n(int64(gap / 2)))
			select {
			case <-time.After(gap + jitter):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("content-type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		switch {
		case resp.StatusCode == http.StatusOK:
			return raw, nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			lastErr = fmt.Errorf("%s: %s", resp.Status, truncate(raw, 300))
			continue
		default:
			// 4xx other than 429: a request defect. Retrying spends money and
			// hides the bug.
			return nil, fmt.Errorf("%s: %s", resp.Status, truncate(raw, 500))
		}
	}
	return nil, fmt.Errorf("exhausted %d attempts: %w", c.maxTry, lastErr)
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "…"
}
