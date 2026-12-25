package client

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

func TestNormalizeServerURL(t *testing.T) {
	cases := []struct {
		in       string
		wantWS   string
		wantHTTP string
	}{
		{"https://mcp.example.com", "wss://mcp.example.com/ws/agent", "https://mcp.example.com"},
		{"http://127.0.0.1:8080/", "ws://127.0.0.1:8080/ws/agent", "http://127.0.0.1:8080"},
		{"wss://mcp.example.com/ws/agent", "wss://mcp.example.com/ws/agent", "https://mcp.example.com"},
		{"https://mcp.example.com/sub", "wss://mcp.example.com/sub/ws/agent", "https://mcp.example.com/sub"},
		{"mcp.example.com:8443", "wss://mcp.example.com:8443/ws/agent", "https://mcp.example.com:8443"},
	}

	for _, tc := range cases {
		gotWS, gotHTTP, err := NormalizeServerURL(tc.in)
		if err != nil {
			t.Fatalf("NormalizeServerURL(%q) error: %v", tc.in, err)
		}
		if gotWS != tc.wantWS || gotHTTP != tc.wantHTTP {
			t.Fatalf("NormalizeServerURL(%q) = (%q, %q), want (%q, %q)", tc.in, gotWS, gotHTTP, tc.wantWS, tc.wantHTTP)
		}
	}
}

func TestDedupCacheAtMostOnce(t *testing.T) {
	cache := NewDedupCache(100, time.Minute)

	// Concurrent duplicate arrivals for the same req_id must execute at most once.
	var execCount int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seen, _ := cache.Begin("req-1")
			if !seen {
				atomic.AddInt32(&execCount, 1)
				time.Sleep(20 * time.Millisecond)
				cache.Complete("req-1", protocol.ToolResultPayload{
					Content: []protocol.ContentBlock{{Type: "text", Text: "ok-once"}},
				})
			}
		}()
	}
	wg.Wait()

	if execCount != 1 {
		t.Fatalf("expected exactly 1 execution, got %d", execCount)
	}

	// Subsequent replay returns cached result with Duplicate=true without re-running.
	seen, res := cache.Begin("req-1")
	if !seen || res == nil || !res.Duplicate || res.IsError || res.Content[0].Text != "ok-once" {
		t.Fatalf("expected cached duplicate result, got seen=%v res=%+v", seen, res)
	}

	// Aborted request must never be re-executed.
	seen2, _ := cache.Begin("req-abort")
	if seen2 {
		t.Fatal("req-abort should not be seen initially")
	}
	cache.Abort("req-abort")
	seen2Again, abortRes := cache.Begin("req-abort")
	if !seen2Again || abortRes == nil || !abortRes.IsError || !abortRes.Duplicate {
		t.Fatalf("expected aborted duplicate refusal, got seen=%v res=%+v", seen2Again, abortRes)
	}
}

func TestNewUUIDv4(t *testing.T) {
	u, err := NewUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	if len(u) != 36 {
		t.Fatalf("expected 36-char UUID, got %q", u)
	}
	if err := protocol.ValidateUUIDToken(u); err != nil {
		t.Fatalf("generated UUID failed validation: %v", err)
	}
}
