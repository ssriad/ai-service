// Redis-backed resume buffer ([16 §3.6], [ADR-0042]). One Redis Stream per run
// holds committed graph NODES (never projected events, D1) so a client can
// resume — on any pod (D3) — with no gap or duplicate. Redis is disposable: a
// failure here loses resumability, never correctness (the graph is truth); so
// writes are best-effort and reads degrade to the graph + in-process hub.
package stream

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/airuntime/platform/internal/domain/execution"
)

// RedisBuffer implements ports.GraphCommitObserver (write side) and provides the
// read helpers the source uses. It is an accelerator, not a source of truth.
type RedisBuffer struct {
	rdb    *redis.Client
	maxLen int64
	ttl    time.Duration
}

// NewRedisBuffer wraps a client. maxLen bounds the per-run stream (size cap) and
// ttl bounds it in time ([16 §3.6] bounded window; [ADR-0000 P6]).
func NewRedisBuffer(rdb *redis.Client, maxLen int64, ttl time.Duration) *RedisBuffer {
	if maxLen <= 0 {
		maxLen = 4096
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &RedisBuffer{rdb: rdb, maxLen: maxLen, ttl: ttl}
}

func key(tenant, run string) string {
	// Tenant-composed prefix ([01 §3.8]).
	return "airuntime:resume:" + tenant + ":" + run
}

// NodesCommitted appends committed nodes to their run's stream. Best-effort and
// bounded: a Redis failure is swallowed (the nodes are still in the graph), so a
// commit is never blocked or failed by the accelerator. Called post-commit by
// the store, off the request's context, so it uses a short bounded one.
func (b *RedisBuffer) NodesCommitted(nodes []execution.Node) {
	if len(nodes) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, n := range nodes {
		payload, err := json.Marshal(n)
		if err != nil {
			continue
		}
		_ = b.rdb.XAdd(ctx, &redis.XAddArgs{
			Stream: key(n.TenantID, n.RunID),
			MaxLen: b.maxLen,
			Approx: true,
			Values: map[string]any{"gs": n.GraphSeq, "n": payload},
		}).Err()
		_ = b.rdb.Expire(ctx, key(n.TenantID, n.RunID), b.ttl).Err()
	}
}

// reachable reports whether Redis answers a ping. A source uses this to choose
// the normal vs degraded path (D3).
func (b *RedisBuffer) reachable(ctx context.Context) bool {
	c, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	return b.rdb.Ping(c).Err() == nil
}

// exists reports whether a run's resume stream is retained.
func (b *RedisBuffer) exists(ctx context.Context, tenant, run string) (bool, error) {
	n, err := b.rdb.Exists(ctx, key(tenant, run)).Result()
	return n > 0, err
}

// retained returns the buffered nodes with graph_seq > from, in order, and the
// Redis entry id of the last one (for the live tail). firstSeq is the graph_seq
// of the earliest retained entry (0 if empty) so the caller can decide whether a
// graph replay is needed for the older, un-retained portion.
func (b *RedisBuffer) retained(ctx context.Context, tenant, run string, from int64) (nodes []execution.Node, lastID string, firstSeq int64, err error) {
	entries, err := b.rdb.XRange(ctx, key(tenant, run), "-", "+").Result()
	if err != nil {
		return nil, "", 0, err
	}
	lastID = "0-0"
	for _, e := range entries {
		lastID = e.ID
		n, ok := decodeEntry(e)
		if !ok {
			continue
		}
		if firstSeq == 0 {
			firstSeq = n.GraphSeq
		}
		if n.GraphSeq > from {
			nodes = append(nodes, n)
		}
	}
	return nodes, lastID, firstSeq, nil
}

// tail blocks for nodes appended after lastID, delivering them (graph_seq > from)
// until the context ends. It is the live continuation ([16 §3.6]).
func (b *RedisBuffer) tail(ctx context.Context, tenant, run string, lastID string, from int64, out chan<- execution.Node) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		res, err := b.rdb.XRead(ctx, &redis.XReadArgs{
			Streams: []string{key(tenant, run), lastID},
			Block:   500 * time.Millisecond,
			Count:   256,
		}).Result()
		if err == redis.Nil {
			continue // block timeout, no new entries — keep waiting
		}
		if err != nil {
			return // Redis went away mid-stream; the source ends this attempt
		}
		for _, stream := range res {
			for _, e := range stream.Messages {
				lastID = e.ID
				n, ok := decodeEntry(e)
				if !ok || n.GraphSeq <= from {
					continue
				}
				from = n.GraphSeq
				select {
				case out <- n:
				case <-ctx.Done():
					return
				}
				if n.Type == execution.NodeOutcome {
					return // terminal
				}
			}
		}
	}
}

func decodeEntry(e redis.XMessage) (execution.Node, bool) {
	raw, ok := e.Values["n"].(string)
	if !ok {
		return execution.Node{}, false
	}
	var n execution.Node
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		return execution.Node{}, false
	}
	return n, true
}
