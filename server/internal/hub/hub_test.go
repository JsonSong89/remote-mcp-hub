package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

func dialAndRegister(t *testing.T, wsURL string, reg protocol.RegisterPayload) (*websocket.Conn, protocol.RegisterAckPayload) {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	b, err := protocol.MarshalEnvelope(protocol.MsgRegister, "", reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, b); err != nil {
		t.Fatal(err)
	}
	_, raw, err := ws.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var env protocol.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	var ack protocol.RegisterAckPayload
	if err := protocol.UnmarshalPayload(env, &ack); err != nil {
		t.Fatal(err)
	}
	return ws, ack
}

func TestHubRedactionAntiHijackAndReconnectTakeover(t *testing.T) {
	h := New(Options{MaxClients: 10}, nil)
	defer h.CloseAll()

	srv := httptest.NewServer(http.HandlerFunc(h.HandleAgentWS))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	secretUUID1 := "550e8400-e29b-41d4-a716-44665544aa11"
	secretUUID2 := "550e8400-e29b-41d4-a716-44665544bb22"
	tool := protocol.ToolSpec{
		Name:        "get_system_info",
		Description: "sysinfo",
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
	}

	// Agent 1 with custom name
	ws1, ack1 := dialAndRegister(t, wsURL, protocol.RegisterPayload{
		ProtocolVersion: protocol.ProtocolVersion,
		UUID:            secretUUID1,
		InstanceID:      "inst-1",
		ReconnectSeq:    1,
		Username:        "admin",
		DisplayName:     "WinServer-2012",
		OS:              "windows",
		Arch:            "amd64",
		Tools:           []protocol.ToolSpec{tool},
	})
	defer ws1.Close()
	if !ack1.OK || ack1.DisplayLabel != "WinServer-2012" {
		t.Fatalf("agent 1 register unexpected: %+v", ack1)
	}

	// Agent 2 without custom name -> must fallback to ****bb22
	ws2, ack2 := dialAndRegister(t, wsURL, protocol.RegisterPayload{
		ProtocolVersion: protocol.ProtocolVersion,
		UUID:            secretUUID2,
		InstanceID:      "inst-2",
		ReconnectSeq:    1,
		Username:        "ops",
		OS:              "linux",
		Arch:            "amd64",
		Tools:           []protocol.ToolSpec{tool},
	})
	defer ws2.Close()
	if !ack2.OK || ack2.DisplayLabel != "****bb22" {
		t.Fatalf("agent 2 register unexpected: %+v", ack2)
	}

	// Verify ZERO UUID leakage in public DTO JSON
	list := h.ListPublicClients()
	if len(list) != 2 {
		t.Fatalf("expected 2 public clients, got %d", len(list))
	}
	rawJSON, _ := json.Marshal(list)
	if strings.Contains(string(rawJSON), secretUUID1) || strings.Contains(string(rawJSON), secretUUID2) {
		t.Fatalf("SECURITY VIOLATION: public DTO leaked full UUID: %s", string(rawJSON))
	}
	if !strings.Contains(string(rawJSON), "WinServer-2012") || !strings.Contains(string(rawJSON), "****bb22") {
		t.Fatalf("expected custom name and masked fallback in JSON: %s", string(rawJSON))
	}

	// Hijack attempt: different InstanceID using secretUUID1 must be REJECTED
	wsHijack, ackHijack := dialAndRegister(t, wsURL, protocol.RegisterPayload{
		ProtocolVersion: protocol.ProtocolVersion,
		UUID:            secretUUID1,
		InstanceID:      "attacker-inst",
		ReconnectSeq:    99,
		Username:        "attacker",
		Tools:           []protocol.ToolSpec{tool},
	})
	wsHijack.Close()
	if ackHijack.OK {
		t.Fatal("expected hijack attempt with different instance_id to be rejected")
	}

	// Legitimate reconnect from SAME InstanceID with higher ReconnectSeq must succeed
	ws1Reconnect, ack1Reconnect := dialAndRegister(t, wsURL, protocol.RegisterPayload{
		ProtocolVersion: protocol.ProtocolVersion,
		UUID:            secretUUID1,
		InstanceID:      "inst-1",
		ReconnectSeq:    2,
		Username:        "admin",
		DisplayName:     "WinServer-2012",
		OS:              "windows",
		Arch:            "amd64",
		Tools:           []protocol.ToolSpec{tool},
	})
	defer ws1Reconnect.Close()
	if !ack1Reconnect.OK {
		t.Fatalf("expected legitimate same-instance reconnect to succeed, got: %+v", ack1Reconnect)
	}
	time.Sleep(50 * time.Millisecond)
	if h.Count() != 2 {
		t.Fatalf("expected count to remain 2 after reconnect takeover, got %d", h.Count())
	}
}

func TestAuthRateLimiter(t *testing.T) {
	rl := NewAuthRateLimiter(3)
	ip := "203.0.113.10"
	if rl.IsBlocked(ip) {
		t.Fatal("fresh IP should not be blocked")
	}
	rl.RecordFailure(ip)
	rl.RecordFailure(ip)
	if rl.IsBlocked(ip) {
		t.Fatal("IP should not be blocked before limit")
	}
	rl.RecordFailure(ip)
	if !rl.IsBlocked(ip) {
		t.Fatal("IP should be blocked once limit reached")
	}
	if rl.IsBlocked("203.0.113.11") {
		t.Fatal("other IP should not be affected")
	}
}
