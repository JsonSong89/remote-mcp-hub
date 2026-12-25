package client

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/JsonSong89/remote-mcp-hub/agent/internal/caps"
	"github.com/JsonSong89/remote-mcp-hub/agent/internal/env"
	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

const (
	AgentVersion       = "0.1.0"
	maxWSMessageBytes  = 4 * 1024 * 1024
	maxConcurrentCalls = 16
	maxReconnectDelay  = 30 * time.Second
)

// Options configures the resilient WebSocket agent client.
type Options struct {
	ServerURL        string
	UUID             string
	Username         string
	DisplayName      string
	Secret           string
	ReadOnly         bool
	CACertPath       string
	InsecureTLS      bool
	Reconnect        bool
	HandshakeTimeout time.Duration
	PingInterval     time.Duration
	PongTimeout      time.Duration
	WriteTimeout     time.Duration

	HostEnv     *env.HostEnv
	Registry    *caps.Registry
	OnConnected func(ack protocol.RegisterAckPayload, httpBase string, attempt uint64)
}

// permanentError signals a registration or authentication failure that must not be retried.
type permanentError struct {
	err error
}

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Client maintains a resilient outbound WebSocket connection to rmcp-server
// with strict at-most-once command execution semantics.
type Client struct {
	opts       Options
	wsURL      string
	httpBase   string
	instanceID string
	tlsConfig  *tls.Config
	dedup      *DedupCache
	seq        uint64
}

// New creates a configured Client.
func New(opts Options) (*Client, error) {
	if opts.Registry == nil || opts.HostEnv == nil {
		return nil, errors.New("registry and host environment are required")
	}
	if err := protocol.ValidateUUIDToken(opts.UUID); err != nil {
		return nil, err
	}
	wsURL, httpBase, err := NormalizeServerURL(opts.ServerURL)
	if err != nil {
		return nil, err
	}
	tlsCfg, err := buildTLSConfig(opts.CACertPath, opts.InsecureTLS)
	if err != nil {
		return nil, err
	}
	instID, err := NewInstanceID()
	if err != nil {
		return nil, err
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = 20 * time.Second
	}
	if opts.PingInterval <= 0 {
		opts.PingInterval = 25 * time.Second
	}
	if opts.PongTimeout <= opts.PingInterval {
		opts.PongTimeout = 90 * time.Second
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = 15 * time.Second
	}

	return &Client{
		opts:       opts,
		wsURL:      wsURL,
		httpBase:   httpBase,
		instanceID: instID,
		tlsConfig:  tlsCfg,
		dedup:      NewDedupCache(4096, 15*time.Minute),
	}, nil
}

// Run connects to the server and loops with jittered exponential backoff if Reconnect is enabled.
func (c *Client) Run(ctx context.Context) error {
	delay := time.Second

	for {
		if ctx.Err() != nil {
			return nil
		}
		attempt := atomic.AddUint64(&c.seq, 1)

		connectedOnce, err := c.runSession(ctx, attempt)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			return nil
		}

		var perm *permanentError
		if errors.As(err, &perm) {
			return perm.err
		}
		if !c.opts.Reconnect {
			return err
		}

		if connectedOnce {
			// Reset backoff after a healthy session drops.
			delay = time.Second
		}
		wait := addJitter(delay)
		log.Printf("[agent] connection lost (%v); reconnecting in %s...", err, wait.Round(100*time.Millisecond))

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}

		delay *= 2
		if delay > maxReconnectDelay {
			delay = maxReconnectDelay
		}
	}
}

func (c *Client) runSession(ctx context.Context, attempt uint64) (bool, error) {
	dialer := websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: c.opts.HandshakeTimeout,
		TLSClientConfig:  c.tlsConfig,
		NetDialContext: (&net.Dialer{
			Timeout:   c.opts.HandshakeTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}

	headers := http.Header{}
	if c.opts.Secret != "" {
		headers.Set("X-Agent-Secret", c.opts.Secret)
	}

	conn, resp, err := dialer.DialContext(ctx, c.wsURL, headers)
	if err != nil {
		if resp != nil {
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				return false, &permanentError{err: fmt.Errorf("server rejected agent secret (HTTP %d)", resp.StatusCode)}
			}
			return false, fmt.Errorf("websocket dial failed (HTTP %d): %w", resp.StatusCode, err)
		}
		return false, fmt.Errorf("websocket dial failed: %w", err)
	}

	var writeMu sync.Mutex
	writeFrame := func(msgType int, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(c.opts.WriteTimeout))
		return conn.WriteMessage(msgType, data)
	}

	conn.SetReadLimit(maxWSMessageBytes)
	_ = conn.SetReadDeadline(time.Now().Add(c.opts.PongTimeout))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(c.opts.PongTimeout))
		return nil
	})
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(c.opts.PongTimeout))
		return writeFrame(websocket.PongMessage, []byte(appData))
	})

	defer conn.Close()

	// Send RegisterPayload
	regPayload := protocol.RegisterPayload{
		ProtocolVersion: protocol.ProtocolVersion,
		UUID:            c.opts.UUID,
		InstanceID:      c.instanceID,
		ReconnectSeq:    attempt,
		Username:        c.opts.Username,
		DisplayName:     c.opts.DisplayName,
		OS:              c.opts.HostEnv.OS,
		Arch:            c.opts.HostEnv.Arch,
		Hostname:        c.opts.HostEnv.Hostname,
		DefaultShell:    c.opts.HostEnv.DefaultShell,
		Shells:          c.opts.HostEnv.Shells,
		Capabilities:    c.opts.Registry.EnabledCaps(),
		ReadOnly:        c.opts.ReadOnly,
		Tools:           c.opts.Registry.ToolSpecs(),
		AgentVersion:    AgentVersion,
	}
	regBytes, err := protocol.MarshalEnvelope(protocol.MsgRegister, "", regPayload)
	if err != nil {
		return false, &permanentError{err: err}
	}
	if err := writeFrame(websocket.TextMessage, regBytes); err != nil {
		return false, fmt.Errorf("send register: %w", err)
	}

	// Wait for RegisterAck
	_, rawAck, err := conn.ReadMessage()
	if err != nil {
		return false, fmt.Errorf("read register ack: %w", err)
	}
	var ackEnv protocol.Envelope
	if err := json.Unmarshal(rawAck, &ackEnv); err != nil || ackEnv.Type != protocol.MsgRegisterAck {
		return false, fmt.Errorf("unexpected register ack frame")
	}
	var ack protocol.RegisterAckPayload
	if err := protocol.UnmarshalPayload(ackEnv, &ack); err != nil {
		return false, fmt.Errorf("decode register ack: %w", err)
	}
	if !ack.OK {
		return false, &permanentError{err: fmt.Errorf("server rejected registration: %s", ack.Error)}
	}

	if c.opts.OnConnected != nil {
		c.opts.OnConnected(ack, c.httpBase, attempt)
	}

	sessCtx, cancelSess := context.WithCancel(ctx)
	defer cancelSess()

	// Graceful close on outer context cancel.
	go func() {
		<-sessCtx.Done()
		if ctx.Err() != nil {
			if b, err := protocol.MarshalEnvelope(protocol.MsgDisconnect, "", nil); err == nil {
				_ = writeFrame(websocket.TextMessage, b)
			}
			_ = writeFrame(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "agent shutdown"))
		}
		_ = conn.Close()
	}()

	// Heartbeat + WebSocket Ping loop.
	go func() {
		ticker := time.NewTicker(c.opts.PingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-sessCtx.Done():
				return
			case <-ticker.C:
				if err := writeFrame(websocket.PingMessage, nil); err != nil {
					cancelSess()
					return
				}
				hb, err := protocol.MarshalEnvelope(protocol.MsgHeartbeat, "", protocol.HeartbeatPayload{
					ActiveSessions: c.opts.Registry.ActiveSessionsCount(),
				})
				if err == nil {
					if err := writeFrame(websocket.TextMessage, hb); err != nil {
						cancelSess()
						return
					}
				}
			}
		}
	}()

	sem := make(chan struct{}, maxConcurrentCalls)

	// Main read loop
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			cancelSess()
			return true, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(c.opts.PongTimeout))

		var envMsg protocol.Envelope
		if err := json.Unmarshal(data, &envMsg); err != nil {
			log.Printf("[agent] ignored malformed frame: %v", err)
			continue
		}

		switch envMsg.Type {
		case protocol.MsgToolCall:
			var call protocol.ToolCallPayload
			if err := protocol.UnmarshalPayload(envMsg, &call); err != nil {
				resBytes, _ := protocol.MarshalEnvelope(protocol.MsgToolResult, envMsg.ReqID, caps.ErrorResult("malformed tool_call payload"))
				_ = writeFrame(websocket.TextMessage, resBytes)
				continue
			}

			// Enforce strict at-most-once idempotency BEFORE launching execution.
			seen, dupResp := c.dedup.Begin(envMsg.ReqID)
			if seen {
				resBytes, _ := protocol.MarshalEnvelope(protocol.MsgToolResult, envMsg.ReqID, dupResp)
				_ = writeFrame(websocket.TextMessage, resBytes)
				continue
			}

			select {
			case sem <- struct{}{}:
				reqID := envMsg.ReqID
				go func() {
					defer func() { <-sem }()
					res := c.opts.Registry.Dispatch(sessCtx, call.Tool, call.Arguments)
					if sessCtx.Err() != nil {
						// Mark aborted so a reconnect or late redelivery will never re-run it.
						c.dedup.Abort(reqID)
						return
					}
					c.dedup.Complete(reqID, res)
					resBytes, err := protocol.MarshalEnvelope(protocol.MsgToolResult, reqID, res)
					if err != nil {
						return
					}
					if err := writeFrame(websocket.TextMessage, resBytes); err != nil {
						log.Printf("[agent] failed sending tool_result for %s: %v", reqID, err)
					}
				}()
			default:
				c.dedup.Abort(envMsg.ReqID)
				resBytes, _ := protocol.MarshalEnvelope(protocol.MsgToolResult, envMsg.ReqID, caps.ErrorResult("agent busy: max concurrent tool calls reached"))
				_ = writeFrame(websocket.TextMessage, resBytes)
			}

		case protocol.MsgDisconnect:
			cancelSess()
			return true, errors.New("server requested disconnect")
		}
	}
}

// NormalizeServerURL accepts http(s):// or ws(s):// URLs and returns both the
// WebSocket registration endpoint and the HTTP base URL for user display.
func NormalizeServerURL(raw string) (wsURL string, httpBase string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("server URL is required")
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", fmt.Errorf("invalid server URL %q: %w", raw, err)
	}
	if u.Host == "" {
		return "", "", fmt.Errorf("server URL %q missing host", raw)
	}

	wsScheme := ""
	httpScheme := ""
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
		wsScheme = "ws"
		httpScheme = "http"
	case "https", "wss":
		wsScheme = "wss"
		httpScheme = "https"
	default:
		return "", "", fmt.Errorf("unsupported URL scheme %q (use http, https, ws, or wss)", u.Scheme)
	}

	cleanPath := strings.TrimRight(u.Path, "/")
	basePath := cleanPath
	wsPath := cleanPath
	if strings.HasSuffix(cleanPath, "/ws/agent") {
		basePath = strings.TrimSuffix(cleanPath, "/ws/agent")
	} else {
		wsPath = cleanPath + "/ws/agent"
	}

	wsU := url.URL{Scheme: wsScheme, Host: u.Host, Path: wsPath, RawQuery: u.RawQuery}
	httpU := url.URL{Scheme: httpScheme, Host: u.Host, Path: basePath}
	return wsU.String(), strings.TrimRight(httpU.String(), "/"), nil
}

func buildTLSConfig(caCertPath string, insecure bool) (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure,
	}
	if strings.TrimSpace(caCertPath) != "" {
		pemData, err := os.ReadFile(caCertPath)
		if err != nil {
			return nil, fmt.Errorf("read ca cert %q: %w", caCertPath, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("no valid PEM certificates found in %q", caCertPath)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

func addJitter(d time.Duration) time.Duration {
	var b [4]byte
	_, _ = rand.Read(b[:])
	// Map uint32 to [0.75, 1.25]
	frac := float64(binary.BigEndian.Uint32(b[:])) / float64(^uint32(0))
	factor := 0.75 + frac*0.5
	return time.Duration(float64(d) * factor)
}
