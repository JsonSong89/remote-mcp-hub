package client

import (
	"fmt"
	"sync"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

type dedupState int

const (
	dedupInFlight dedupState = iota + 1
	dedupCompleted
	dedupAborted
)

type dedupEntry struct {
	reqID     string
	state     dedupState
	result    protocol.ToolResultPayload
	updatedAt time.Time
}

// DedupCache enforces strict at-most-once execution semantics on the agent.
// Once a req_id is observed, it will NEVER be executed a second time within TTL,
// even across WebSocket reconnects.
type DedupCache struct {
	mu      sync.Mutex
	entries map[string]*dedupEntry
	order   []string
	maxSize int
	ttl     time.Duration
}

// NewDedupCache creates a bounded TTL deduplication cache.
func NewDedupCache(maxSize int, ttl time.Duration) *DedupCache {
	if maxSize <= 0 {
		maxSize = 4096
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &DedupCache{
		entries: make(map[string]*dedupEntry, 64),
		maxSize: maxSize,
		ttl:     ttl,
	}
}

// Begin atomically checks whether reqID has already been seen.
// If it has NOT been seen, reqID is immediately recorded as in-flight and (false, nil) is returned.
// If it HAS been seen, (true, response) is returned so the caller MUST NOT re-execute the tool.
func (d *DedupCache) Begin(reqID string) (bool, *protocol.ToolResultPayload) {
	if reqID == "" {
		// Reject empty reqIDs to guarantee idempotency keys are always present.
		res := protocol.ToolResultPayload{
			IsError:   true,
			Duplicate: false,
			Content:   []protocol.ContentBlock{{Type: "text", Text: "missing req_id: refused to execute without idempotency key"}},
		}
		return true, &res
	}

	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()

	d.pruneExpiredLocked(now)

	if existing, ok := d.entries[reqID]; ok {
		switch existing.state {
		case dedupCompleted:
			copied := existing.result
			copied.Duplicate = true
			return true, &copied
		case dedupInFlight:
			res := protocol.ToolResultPayload{
				IsError:   true,
				Duplicate: true,
				Content:   []protocol.ContentBlock{{Type: "text", Text: fmt.Sprintf("duplicate req_id %q ignored: command is already executing", reqID)}},
			}
			return true, &res
		default: // dedupAborted
			res := protocol.ToolResultPayload{
				IsError:   true,
				Duplicate: true,
				Content:   []protocol.ContentBlock{{Type: "text", Text: fmt.Sprintf("duplicate req_id %q ignored: previous attempt was aborted and is not retried to prevent duplicate execution", reqID)}},
			}
			return true, &res
		}
	}

	// Evict oldest entries if at capacity.
	for len(d.entries) >= d.maxSize && len(d.order) > 0 {
		oldest := d.order[0]
		d.order = d.order[1:]
		if e, ok := d.entries[oldest]; ok && e.state != dedupInFlight {
			delete(d.entries, oldest)
		}
	}

	d.entries[reqID] = &dedupEntry{
		reqID:     reqID,
		state:     dedupInFlight,
		updatedAt: now,
	}
	d.order = append(d.order, reqID)
	return false, nil
}

// Complete stores the final result for a req_id.
func (d *DedupCache) Complete(reqID string, res protocol.ToolResultPayload) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e, ok := d.entries[reqID]; ok {
		e.state = dedupCompleted
		e.result = res
		e.updatedAt = time.Now()
	}
}

// Abort marks an in-flight req_id as aborted so it can never be re-executed.
func (d *DedupCache) Abort(reqID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e, ok := d.entries[reqID]; ok {
		e.state = dedupAborted
		e.updatedAt = time.Now()
	}
}

func (d *DedupCache) pruneExpiredLocked(now time.Time) {
	kept := d.order[:0]
	for _, id := range d.order {
		e, ok := d.entries[id]
		if !ok {
			continue
		}
		if e.state != dedupInFlight && now.Sub(e.updatedAt) > d.ttl {
			delete(d.entries, id)
			continue
		}
		kept = append(kept, id)
	}
	d.order = kept
}
