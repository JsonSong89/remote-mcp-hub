package mcpbridge

import (
	"context"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
	"github.com/JsonSong89/remote-mcp-hub/server/internal/hub"
)

type ctxKeyAgent struct{}

// Bridge exposes each connected agent's dynamically reported tools over
// Streamable HTTP (/mcp, /mcp/{uuid}).
type Bridge struct {
	hub        *hub.Hub
	limiter    *hub.AuthRateLimiter
	trustProxy bool

	streamableHandler *mcp.StreamableHTTPHandler
}

// New creates a Bridge wired to h.
func New(h *hub.Hub, limiter *hub.AuthRateLimiter, trustProxy bool) *Bridge {
	b := &Bridge{
		hub:        h,
		limiter:    limiter,
		trustProxy: trustProxy,
	}

	getServer := func(r *http.Request) *mcp.Server {
		if a, ok := r.Context().Value(ctxKeyAgent{}).(*hub.AgentConn); ok && a != nil {
			return a.MCPServer()
		}
		return nil
	}

	b.streamableHandler = mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})

	return b
}

// BuildAgentMCPServer constructs an *mcp.Server dynamically populated with the
// exact ToolSpecs reported by agent, forwarding every tool invocation transparently.
func BuildAgentMCPServer(h *hub.Hub, agent *hub.AgentConn) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "remote-mcp-hub",
		Version: hub.ServerVersion,
	}, nil)

	for _, spec := range agent.Tools() {
		toolName := spec.Name
		srv.AddTool(&mcp.Tool{
			Name:        spec.Name,
			Description: spec.Description,
			InputSchema: spec.InputSchema,
			Annotations: convertAnnotations(spec.Annotations),
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			res, err := h.CallTool(ctx, agent, toolName, req.Params.Arguments)
			if err != nil {
				return &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
				}, nil
			}
			return convertToolResult(res), nil
		})
	}
	return srv
}

// RegisterRoutes mounts Streamable HTTP endpoints onto mux.
func (b *Bridge) RegisterRoutes(mux *http.ServeMux) {
	// Streamable HTTP (2025-03-26)
	mux.HandleFunc("/mcp", b.handleStreamableHeader)
	mux.HandleFunc("/mcp/{uuid}", b.handleStreamablePath)
}

func (b *Bridge) handleStreamableHeader(w http.ResponseWriter, r *http.Request) {
	uuid := extractBearerToken(r)
	b.serveStreamableWithUUID(w, r, uuid)
}

func (b *Bridge) handleStreamablePath(w http.ResponseWriter, r *http.Request) {
	uuid := r.PathValue("uuid")
	b.serveStreamableWithUUID(w, r, uuid)
}

func (b *Bridge) serveStreamableWithUUID(w http.ResponseWriter, r *http.Request, uuid string) {
	agent, ok := b.authenticate(w, r, uuid)
	if !ok {
		return
	}
	reqWithAgent := r.WithContext(context.WithValue(r.Context(), ctxKeyAgent{}, agent))
	b.streamableHandler.ServeHTTP(w, reqWithAgent)
}

func (b *Bridge) authenticate(w http.ResponseWriter, r *http.Request, uuid string) (*hub.AgentConn, bool) {
	ip := hub.ClientIP(r, b.trustProxy)
	if b.limiter.IsBlocked(ip) {
		http.Error(w, "too many failed authentication attempts; try again later", http.StatusTooManyRequests)
		return nil, false
	}
	if uuid == "" {
		b.rejectUnauthorized(w, r)
		return nil, false
	}
	agent, ok := b.hub.LookupByUUID(uuid)
	if !ok {
		b.rejectUnauthorized(w, r)
		return nil, false
	}
	return agent, true
}

func (b *Bridge) rejectUnauthorized(w http.ResponseWriter, r *http.Request) {
	ip := hub.ClientIP(r, b.trustProxy)
	if b.limiter.RecordFailure(ip) {
		http.Error(w, "too many failed authentication attempts; try again later", http.StatusTooManyRequests)
		return
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="remote-mcp-hub"`)
	http.Error(w, "unauthorized: invalid or offline session UUID", http.StatusUnauthorized)
}

func extractBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func convertAnnotations(in *protocol.ToolAnnotations) *mcp.ToolAnnotations {
	if in == nil {
		return nil
	}
	destructive := in.DestructiveHint
	openWorld := in.OpenWorldHint
	return &mcp.ToolAnnotations{
		ReadOnlyHint:    in.ReadOnlyHint,
		DestructiveHint: &destructive,
		IdempotentHint:  in.IdempotentHint,
		OpenWorldHint:   &openWorld,
	}
}

func convertToolResult(in protocol.ToolResultPayload) *mcp.CallToolResult {
	blocks := make([]mcp.Content, 0, len(in.Content))
	for _, c := range in.Content {
		blocks = append(blocks, &mcp.TextContent{Text: c.Text})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, &mcp.TextContent{Text: ""})
	}
	return &mcp.CallToolResult{
		IsError: in.IsError,
		Content: blocks,
	}
}
