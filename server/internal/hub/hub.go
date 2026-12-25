package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

const (
	ServerVersion     = "0.1.0"
	maxWSMessageBytes = 4 * 1024 * 1024
	wsPingInterval    = 25 * time.Second
	wsPongTimeout     = 90 * time.Second
	wsWriteTimeout    = 15 * time.Second
	registerTimeout   = 15 * time.Second
)

var (
	ErrAgentNotFound     = errors.New("agent not found or offline")
	ErrAgentDisconnected = errors.New("agent disconnected while command was in flight (not retried to prevent duplicate execution)")
)

// PublicClientInfo is the strictly redacted DTO returned by the public Web UI and API.
// By design it contains NO UUID, NO private IP, and NO filesystem paths.
type PublicClientInfo struct {
	ConnID         string    `json:"id"`
	Username       string    `json:"username"`
	DisplayName    string    `json:"display_name"`
	HasCustomName  bool      `json:"has_custom_name"`
	OS             string    `json:"os"`
	Arch           string    `json:"arch"`
	DefaultShell   string    `json:"default_shell"`
	Shells         []string  `json:"shells"`
	Capabilities   []string  `json:"capabilities"`
	ToolCount      int       `json:"tool_count"`
	ReadOnly       bool      `json:"readonly"`
	ConnectedAt    time.Time `json:"connected_at"`
	ActiveSessions int       `json:"active_sessions"`
}

// Options configures the central agent Hub.
type Options struct {
	Secret      string
	MaxClients  int
	CallTimeout time.Duration
}

// MCPServerBuilder constructs a dynamic per-agent MCP Server from the agent's reported ToolSpecs.
type MCPServerBuilder func(h *Hub, agent *AgentConn) *mcp.Server

// AgentConn represents a single connected remote agent.
type AgentConn struct {
	connID       string
	uuidHash     [32]byte
	uuidMask     string
	instanceHash [32]byte
	hasInstance  bool
	reconnectSeq uint64

	info      PublicClientInfo
	tools     []protocol.ToolSpec
	mcpServer *mcp.Server

	ws      *websocket.Conn
	writeMu sync.Mutex

	pendMu   sync.Mutex
	pending  map[string]chan protocol.ToolResultPayload
	closed   chan struct{}
	closeOne sync.Once

	activeSessions atomic.Int32
}

// ConnID returns the server-assigned opaque connection ID.
func (a *AgentConn) ConnID() string { return a.connID }

// UUIDHash returns the SHA-256 digest of the agent's temporary auth UUID.
func (a *AgentConn) UUIDHash() [32]byte { return a.uuidHash }

// DisplayName returns the safe public display label.
func (a *AgentConn) DisplayName() string { return a.info.DisplayName }

// Tools returns a copy of the agent's dynamically registered ToolSpecs.
func (a *AgentConn) Tools() []protocol.ToolSpec {
	return slices.Clone(a.tools)
}

// MCPServer returns the per-agent MCP Server instance.
func (a *AgentConn) MCPServer() *mcp.Server { return a.mcpServer }

func (a *AgentConn) publicSnapshot() PublicClientInfo {
	cp := a.info
	cp.ActiveSessions = int(a.activeSessions.Load())
	return cp
}

func (a *AgentConn) writeFrame(msgType int, data []byte) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_ = a.ws.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return a.ws.WriteMessage(msgType, data)
}

func (a *AgentConn) close(reason string) {
	a.closeOne.Do(func() {
		close(a.closed)
		if reason != "" {
			_ = a.writeFrame(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, reason))
		}
		_ = a.ws.Close()

		a.pendMu.Lock()
		for id, ch := range a.pending {
			close(ch)
			delete(a.pending, id)
		}
		a.pendMu.Unlock()
	})
}

// Hub manages active agent connections indexed strictly by SHA-256(UUID).
type Hub struct {
	opts      Options
	builder   MCPServerBuilder
	upgrader  websocket.Upgrader
	connSeq   atomic.Uint64
	mu        sync.RWMutex
	agents    map[[32]byte]*AgentConn
	onRemoved func(uuidHash [32]byte)
}

// New creates a new Hub.
func New(opts Options, builder MCPServerBuilder) *Hub {
	if opts.MaxClients <= 0 {
		opts.MaxClients = 100
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = 330 * time.Second
	}
	return &Hub{
		opts:    opts,
		builder: builder,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  16 * 1024,
			WriteBufferSize: 16 * 1024,
			CheckOrigin:     func(*http.Request) bool { return true },
		},
		agents: make(map[[32]byte]*AgentConn),
	}
}

// SetOnRemoved registers an optional callback invoked whenever an agent is unregistered.
func (h *Hub) SetOnRemoved(fn func(uuidHash [32]byte)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onRemoved = fn
}

// HashUUID computes the SHA-256 key used for constant-time map lookup without retaining plaintext UUIDs.
func HashUUID(uuid string) [32]byte {
	return sha256.Sum256([]byte(uuid))
}

// LookupByUUID finds an online AgentConn by its temporary UUID.
func (h *Hub) LookupByUUID(uuid string) (*AgentConn, bool) {
	if protocol.ValidateUUIDToken(uuid) != nil {
		return nil, false
	}
	return h.LookupByHash(HashUUID(uuid))
}

// LookupByHash finds an online AgentConn by SHA-256(UUID).
func (h *Hub) LookupByHash(hash [32]byte) (*AgentConn, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	a, ok := h.agents[hash]
	return a, ok
}

// Count returns the number of currently online agents.
func (h *Hub) Count() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.agents)
}

// ListPublicClients returns a sorted slice of strictly redacted online agents.
func (h *Hub) ListPublicClients() []PublicClientInfo {
	h.mu.RLock()
	out := make([]PublicClientInfo, 0, len(h.agents))
	for _, a := range h.agents {
		out = append(out, a.publicSnapshot())
	}
	h.mu.RUnlock()

	slices.SortFunc(out, func(a, b PublicClientInfo) int {
		if a.ConnectedAt.Before(b.ConnectedAt) {
			return -1
		}
		if a.ConnectedAt.After(b.ConnectedAt) {
			return 1
		}
		return 0
	})
	return out
}

// CloseAll gracefully disconnects every online agent (used during server shutdown).
func (h *Hub) CloseAll() {
	h.mu.Lock()
	list := make([]*AgentConn, 0, len(h.agents))
	for k, a := range h.agents {
		list = append(list, a)
		delete(h.agents, k)
	}
	h.mu.Unlock()
	for _, a := range list {
		a.close("server shutdown")
	}
}

// CallTool forwards a single MCP tool call to agent with strict at-most-once semantics.
// On network failure, disconnect, or timeout, it NEVER retries dispatch — returning an error instead.
func (h *Hub) CallTool(ctx context.Context, agent *AgentConn, toolName string, args json.RawMessage) (protocol.ToolResultPayload, error) {
	if agent == nil {
		return protocol.ToolResultPayload{}, ErrAgentNotFound
	}
	select {
	case <-agent.closed:
		return protocol.ToolResultPayload{}, ErrAgentDisconnected
	default:
	}

	reqID := newReqID()
	respCh := make(chan protocol.ToolResultPayload, 1)

	agent.pendMu.Lock()
	select {
	case <-agent.closed:
		agent.pendMu.Unlock()
		return protocol.ToolResultPayload{}, ErrAgentDisconnected
	default:
		agent.pending[reqID] = respCh
	}
	agent.pendMu.Unlock()

	cleanup := func() {
		agent.pendMu.Lock()
		delete(agent.pending, reqID)
		agent.pendMu.Unlock()
	}

	rawArgs := args
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}

	frame, err := protocol.MarshalEnvelope(protocol.MsgToolCall, reqID, protocol.ToolCallPayload{
		Tool:      toolName,
		Arguments: rawArgs,
	})
	if err != nil {
		cleanup()
		return protocol.ToolResultPayload{}, fmt.Errorf("marshal tool_call: %w", err)
	}

	if err := agent.writeFrame(websocket.TextMessage, frame); err != nil {
		cleanup()
		return protocol.ToolResultPayload{}, fmt.Errorf("failed sending command to remote agent (not retried): %w", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, h.opts.CallTimeout)
	defer cancel()

	select {
	case res, ok := <-respCh:
		cleanup()
		if !ok {
			return protocol.ToolResultPayload{}, ErrAgentDisconnected
		}
		return res, nil
	case <-agent.closed:
		cleanup()
		return protocol.ToolResultPayload{}, ErrAgentDisconnected
	case <-callCtx.Done():
		cleanup()
		return protocol.ToolResultPayload{}, fmt.Errorf("tool call %q timed out or cancelled (not retried to prevent duplicate execution): %w", toolName, callCtx.Err())
	}
}

// HandleAgentWS handles inbound WebSocket registrations from remote rmcp-agent binaries.
func (h *Hub) HandleAgentWS(w http.ResponseWriter, r *http.Request) {
	if h.opts.Secret != "" {
		provided := r.Header.Get("X-Agent-Secret")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(h.opts.Secret)) != 1 {
			http.Error(w, "unauthorized agent secret", http.StatusUnauthorized)
			return
		}
	}

	ws, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[hub] websocket upgrade failed: %v", err)
		return
	}
	ws.SetReadLimit(maxWSMessageBytes)
	_ = ws.SetReadDeadline(time.Now().Add(registerTimeout))

	_, data, err := ws.ReadMessage()
	if err != nil {
		_ = ws.Close()
		return
	}

	var env protocol.Envelope
	if err := json.Unmarshal(data, &env); err != nil || env.Type != protocol.MsgRegister {
		sendRegisterError(ws, "first frame must be a valid register envelope")
		_ = ws.Close()
		return
	}

	var reg protocol.RegisterPayload
	if err := protocol.UnmarshalPayload(env, &reg); err != nil {
		sendRegisterError(ws, "invalid register payload: "+err.Error())
		_ = ws.Close()
		return
	}

	agent, superseded, err := h.registerAgent(ws, reg)
	if err != nil {
		sendRegisterError(ws, err.Error())
		_ = ws.Close()
		return
	}
	if superseded != nil {
		log.Printf("[hub] superseding stale connection %s with %s for %s (%s)", superseded.connID, agent.connID, agent.info.DisplayName, agent.uuidMask)
		superseded.close("superseded by reconnect")
	}

	ackBytes, _ := protocol.MarshalEnvelope(protocol.MsgRegisterAck, "", protocol.RegisterAckPayload{
		OK:           true,
		ConnID:       agent.connID,
		DisplayLabel: agent.info.DisplayName,
	})
	if err := agent.writeFrame(websocket.TextMessage, ackBytes); err != nil {
		h.unregisterAgent(agent)
		agent.close("")
		return
	}

	log.Printf("[hub] agent online conn=%s user=%q label=%q mask=%s os=%s/%s shells=%v tools=%d",
		agent.connID, agent.info.Username, agent.info.DisplayName, agent.uuidMask,
		agent.info.OS, agent.info.Arch, agent.info.Shells, agent.info.ToolCount)

	h.serveAgentLoop(agent)
}

func (h *Hub) registerAgent(ws *websocket.Conn, reg protocol.RegisterPayload) (*AgentConn, *AgentConn, error) {
	if reg.ProtocolVersion != protocol.ProtocolVersion {
		return nil, nil, fmt.Errorf("unsupported protocol_version %q (expected %q)", reg.ProtocolVersion, protocol.ProtocolVersion)
	}
	if err := protocol.ValidateUUIDToken(reg.UUID); err != nil {
		return nil, nil, err
	}
	if err := protocol.ValidateToolSpecs(reg.Tools); err != nil {
		return nil, nil, fmt.Errorf("invalid tools: %w", err)
	}

	uuidHash := HashUUID(reg.UUID)
	uuidMask := protocol.MaskUUID(reg.UUID)
	displayLabel, hasCustom := protocol.ComputeDisplayLabel(reg.DisplayName, reg.UUID)

	var instHash [32]byte
	hasInst := reg.InstanceID != ""
	if hasInst {
		instHash = sha256.Sum256([]byte(reg.InstanceID))
	}

	shellNames := make([]string, 0, len(reg.Shells))
	for _, sh := range reg.Shells {
		if sh.Name != "" {
			shellNames = append(shellNames, sh.Name)
		}
	}

	connID := fmt.Sprintf("conn_%d", h.connSeq.Add(1))
	agent := &AgentConn{
		connID:       connID,
		uuidHash:     uuidHash,
		uuidMask:     uuidMask,
		instanceHash: instHash,
		hasInstance:  hasInst,
		reconnectSeq: reg.ReconnectSeq,
		info: PublicClientInfo{
			ConnID:        connID,
			Username:      protocol.SanitizeUsername(reg.Username),
			DisplayName:   displayLabel,
			HasCustomName: hasCustom,
			OS:            reg.OS,
			Arch:          reg.Arch,
			DefaultShell:  reg.DefaultShell,
			Shells:        shellNames,
			Capabilities:  slices.Clone(reg.Capabilities),
			ToolCount:     len(reg.Tools),
			ReadOnly:      reg.ReadOnly,
			ConnectedAt:   time.Now().UTC(),
		},
		tools:   slices.Clone(reg.Tools),
		ws:      ws,
		pending: make(map[string]chan protocol.ToolResultPayload),
		closed:  make(chan struct{}),
	}

	if h.builder != nil {
		agent.mcpServer = h.builder(h, agent)
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	var superseded *AgentConn
	if existing, exists := h.agents[uuidHash]; exists {
		// Allow seamless reconnect ONLY from the exact same running agent process (matching instance_id + monotonic seq).
		if hasInst && existing.hasInstance &&
			subtle.ConstantTimeCompare(instHash[:], existing.instanceHash[:]) == 1 &&
			reg.ReconnectSeq > existing.reconnectSeq {
			superseded = existing
		} else {
			return nil, nil, errors.New("uuid already in use by another active agent")
		}
	} else if len(h.agents) >= h.opts.MaxClients {
		return nil, nil, fmt.Errorf("server reached maximum online agents (%d)", h.opts.MaxClients)
	}

	h.agents[uuidHash] = agent
	return agent, superseded, nil
}

func (h *Hub) unregisterAgent(agent *AgentConn) {
	h.mu.Lock()
	removed := false
	if cur, ok := h.agents[agent.uuidHash]; ok && cur == agent {
		delete(h.agents, agent.uuidHash)
		removed = true
	}
	cb := h.onRemoved
	h.mu.Unlock()

	if removed {
		log.Printf("[hub] agent offline conn=%s label=%q mask=%s", agent.connID, agent.info.DisplayName, agent.uuidMask)
		if cb != nil {
			cb(agent.uuidHash)
		}
	}
}

func (h *Hub) serveAgentLoop(agent *AgentConn) {
	defer func() {
		h.unregisterAgent(agent)
		agent.close("")
	}()

	_ = agent.ws.SetReadDeadline(time.Now().Add(wsPongTimeout))
	agent.ws.SetPongHandler(func(string) error {
		_ = agent.ws.SetReadDeadline(time.Now().Add(wsPongTimeout))
		return nil
	})
	agent.ws.SetPingHandler(func(appData string) error {
		_ = agent.ws.SetReadDeadline(time.Now().Add(wsPongTimeout))
		return agent.writeFrame(websocket.PongMessage, []byte(appData))
	})

	// Periodic server-side Ping keepalive for high-latency NAT traversal.
	go func() {
		ticker := time.NewTicker(wsPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-agent.closed:
				return
			case <-ticker.C:
				if err := agent.writeFrame(websocket.PingMessage, nil); err != nil {
					agent.close("")
					return
				}
			}
		}
	}()

	for {
		_, data, err := agent.ws.ReadMessage()
		if err != nil {
			return
		}
		_ = agent.ws.SetReadDeadline(time.Now().Add(wsPongTimeout))

		var env protocol.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}

		switch env.Type {
		case protocol.MsgToolResult:
			var res protocol.ToolResultPayload
			if err := protocol.UnmarshalPayload(env, &res); err != nil {
				continue
			}
			agent.pendMu.Lock()
			ch, ok := agent.pending[env.ReqID]
			if ok {
				delete(agent.pending, env.ReqID)
			}
			agent.pendMu.Unlock()
			if ok {
				select {
				case ch <- res:
				default:
				}
			}

		case protocol.MsgHeartbeat:
			var hb protocol.HeartbeatPayload
			if err := protocol.UnmarshalPayload(env, &hb); err == nil {
				agent.activeSessions.Store(int32(hb.ActiveSessions))
			}

		case protocol.MsgDisconnect:
			return
		}
	}
}

func sendRegisterError(ws *websocket.Conn, msg string) {
	b, _ := protocol.MarshalEnvelope(protocol.MsgRegisterAck, "", protocol.RegisterAckPayload{
		OK:    false,
		Error: msg,
	})
	_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = ws.WriteMessage(websocket.TextMessage, b)
}

func newReqID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
