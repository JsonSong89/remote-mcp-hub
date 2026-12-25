package mcpbridge_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
	"github.com/JsonSong89/remote-mcp-hub/server/internal/hub"
	"github.com/JsonSong89/remote-mcp-hub/server/internal/mcpbridge"
	"github.com/JsonSong89/remote-mcp-hub/server/internal/web"
)

type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (b *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

func startMockAgent(t *testing.T, wsURL, uuid, name string) (cancel func(), callCount *atomic.Int32) {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("mock agent dial failed: %v", err)
	}

	reg := protocol.RegisterPayload{
		ProtocolVersion: protocol.ProtocolVersion,
		UUID:            uuid,
		InstanceID:      "mock-inst-" + uuid,
		ReconnectSeq:    1,
		Username:        "winops",
		DisplayName:     name,
		OS:              "windows",
		Arch:            "amd64",
		DefaultShell:    "pwsh",
		Shells: []protocol.ShellInfo{
			{Name: "pwsh", Family: protocol.ShellFamilyPowerShell, Default: true},
			{Name: "gitbash", Family: protocol.ShellFamilyPosix},
		},
		Capabilities: []string{"sysinfo", "shell"},
		Tools: []protocol.ToolSpec{
			{
				Name:        "echo_shell",
				Description: "Dynamic test tool reported by mock agent",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"shell":{"type":"string","enum":["pwsh","gitbash"]},"msg":{"type":"string"}},"required":["msg"]}`),
			},
		},
		AgentVersion: "test",
	}

	regBytes, _ := protocol.MarshalEnvelope(protocol.MsgRegister, "", reg)
	if err := ws.WriteMessage(websocket.TextMessage, regBytes); err != nil {
		t.Fatalf("write register: %v", err)
	}
	_, ackRaw, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("read ack: %v", err)
	}
	var env protocol.Envelope
	_ = json.Unmarshal(ackRaw, &env)
	var ack protocol.RegisterAckPayload
	_ = protocol.UnmarshalPayload(env, &ack)
	if !ack.OK {
		t.Fatalf("mock agent register rejected: %+v", ack)
	}

	count := &atomic.Int32{}
	go func() {
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var in protocol.Envelope
			if err := json.Unmarshal(data, &in); err != nil {
				continue
			}
			if in.Type == protocol.MsgToolCall {
				count.Add(1)
				var call protocol.ToolCallPayload
				_ = protocol.UnmarshalPayload(in, &call)
				var args struct {
					Shell string `json:"shell"`
					Msg   string `json:"msg"`
				}
				_ = json.Unmarshal(call.Arguments, &args)
				res := protocol.ToolResultPayload{
					Content: []protocol.ContentBlock{
						{Type: "text", Text: "ran[" + args.Shell + "]: " + args.Msg},
					},
				}
				out, _ := protocol.MarshalEnvelope(protocol.MsgToolResult, in.ReqID, res)
				_ = ws.WriteMessage(websocket.TextMessage, out)
			}
		}
	}()

	return func() {
		_ = ws.Close()
	}, count
}

func TestEndToEndStreamableHTTPAndLegacySSE(t *testing.T) {
	h := hub.New(hub.Options{MaxClients: 10, CallTimeout: 10 * time.Second}, mcpbridge.BuildAgentMCPServer)
	defer h.CloseAll()

	limiter := hub.NewAuthRateLimiter(50)
	bridge := mcpbridge.New(h, limiter, false)
	webUI := web.New(h, "", false)

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/agent", h.HandleAgentWS)
	bridge.RegisterRoutes(mux)
	webUI.RegisterRoutes(mux)

	ts := httptest.NewServer(mux)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/agent"
	uuid := "11112222-3333-4444-5555-666677778899"
	stopAgent, calls := startMockAgent(t, wsURL, uuid, "")

	// 1. Public /api/clients must NOT expose UUID and must show ****8899
	resp, err := http.Get(ts.URL + "/api/clients")
	if err != nil {
		t.Fatalf("GET /api/clients failed: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(bodyBytes), uuid) {
		t.Fatalf("SECURITY VIOLATION: /api/clients leaked UUID: %s", string(bodyBytes))
	}
	if !strings.Contains(string(bodyBytes), "****8899") {
		t.Fatalf("expected masked fallback ****8899 in /api/clients: %s", string(bodyBytes))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 2. Streamable HTTP via Path (/mcp/{uuid})
	t.Run("StreamableHTTP_Path", func(t *testing.T) {
		c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
		sess, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: ts.URL + "/mcp/" + uuid,
		}, nil)
		if err != nil {
			t.Fatalf("connect streamable path failed: %v", err)
		}
		defer sess.Close()

		tools, err := sess.ListTools(ctx, nil)
		if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "echo_shell" {
			t.Fatalf("unexpected tools list: %+v err=%v", tools, err)
		}

		res, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "echo_shell",
			Arguments: map[string]any{"shell": "gitbash", "msg": "hello-path"},
		})
		if err != nil || res.IsError {
			t.Fatalf("CallTool failed: res=%+v err=%v", res, err)
		}
		txt := res.Content[0].(*mcp.TextContent).Text
		if txt != "ran[gitbash]: hello-path" {
			t.Fatalf("unexpected tool output: %q", txt)
		}
	})

	// 3. Streamable HTTP via Bearer Header (/mcp)
	t.Run("StreamableHTTP_Bearer", func(t *testing.T) {
		c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
		httpClient := &http.Client{
			Transport: &bearerRoundTripper{token: uuid, base: http.DefaultTransport},
		}
		sess, err := c.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   ts.URL + "/mcp",
			HTTPClient: httpClient,
		}, nil)
		if err != nil {
			t.Fatalf("connect streamable bearer failed: %v", err)
		}
		defer sess.Close()

		res, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "echo_shell",
			Arguments: map[string]any{"shell": "pwsh", "msg": "hello-bearer"},
		})
		if err != nil || res.IsError {
			t.Fatalf("CallTool bearer failed: res=%+v err=%v", res, err)
		}
		txt := res.Content[0].(*mcp.TextContent).Text
		if txt != "ran[pwsh]: hello-bearer" {
			t.Fatalf("unexpected tool output: %q", txt)
		}
	})

	// 4. Legacy SSE via Path (/sse/{uuid})
	t.Run("LegacySSE_Path", func(t *testing.T) {
		c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
		sess, err := c.Connect(ctx, &mcp.SSEClientTransport{
			Endpoint: ts.URL + "/sse/" + uuid,
		}, nil)
		if err != nil {
			t.Fatalf("connect legacy SSE path failed: %v", err)
		}
		defer sess.Close()

		res, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "echo_shell",
			Arguments: map[string]any{"shell": "pwsh", "msg": "hello-sse"},
		})
		if err != nil || res.IsError {
			t.Fatalf("CallTool SSE failed: res=%+v err=%v", res, err)
		}
		txt := res.Content[0].(*mcp.TextContent).Text
		if txt != "ran[pwsh]: hello-sse" {
			t.Fatalf("unexpected SSE tool output: %q", txt)
		}
	})

	// 5. Legacy SSE via Bearer Header (/sse)
	t.Run("LegacySSE_Bearer", func(t *testing.T) {
		c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
		httpClient := &http.Client{
			Transport: &bearerRoundTripper{token: uuid, base: http.DefaultTransport},
		}
		sess, err := c.Connect(ctx, &mcp.SSEClientTransport{
			Endpoint:   ts.URL + "/sse",
			HTTPClient: httpClient,
		}, nil)
		if err != nil {
			t.Fatalf("connect legacy SSE bearer failed: %v", err)
		}
		defer sess.Close()

		res, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "echo_shell",
			Arguments: map[string]any{"shell": "gitbash", "msg": "hello-sse-bearer"},
		})
		if err != nil || res.IsError {
			t.Fatalf("CallTool SSE bearer failed: res=%+v err=%v", res, err)
		}
		txt := res.Content[0].(*mcp.TextContent).Text
		if txt != "ran[gitbash]: hello-sse-bearer" {
			t.Fatalf("unexpected SSE bearer output: %q", txt)
		}
	})

	if calls.Load() != 4 {
		t.Fatalf("expected exactly 4 tool invocations, got %d", calls.Load())
	}

	// 6. Disconnect agent -> UUID must immediately return 401
	stopAgent()
	deadline := time.Now().Add(3 * time.Second)
	for h.Count() > 0 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if h.Count() != 0 {
		t.Fatalf("expected hub count 0 after agent disconnect, got %d", h.Count())
	}

	unauthResp, err := http.Post(ts.URL+"/mcp/"+uuid, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after agent disconnect, got %d", unauthResp.StatusCode)
	}
}
