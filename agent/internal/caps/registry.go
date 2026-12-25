package caps

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/JsonSong89/remote-mcp-hub/agent/internal/env"
	"github.com/JsonSong89/remote-mcp-hub/agent/internal/shell"
	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

// ToolHandler executes a single dynamic MCP tool on the agent.
type ToolHandler func(ctx context.Context, args json.RawMessage) protocol.ToolResultPayload

// RegisteredTool pairs a dynamic MCP ToolSpec with its local execution handler.
type RegisteredTool struct {
	Spec    protocol.ToolSpec
	Handler ToolHandler
}

// Options configures which capability modules and guardrails are active.
type Options struct {
	HostEnv        *env.HostEnv
	DisplayName    string
	Username       string
	EnabledCaps    []string
	ReadOnly       bool
	RootDir        string
	MaxSessions    int
	MaxOutputBytes int
}

// Registry holds the selectively registered MCP tools for this agent.
type Registry struct {
	opts        Options
	sessions    *shell.SessionManager
	enabledCaps []string
	specs       []protocol.ToolSpec
	handlers    map[string]ToolHandler
}

// NewRegistry inspects opts and builds the dynamic tool set tailored to the local host.
func NewRegistry(opts Options) (*Registry, error) {
	if opts.HostEnv == nil {
		return nil, fmt.Errorf("host environment is required")
	}
	if opts.MaxOutputBytes <= 0 {
		opts.MaxOutputBytes = shell.DefaultMaxOutput
	}
	if opts.MaxSessions <= 0 {
		opts.MaxSessions = 8
	}

	capSet := make(map[string]bool)
	for _, c := range opts.EnabledCaps {
		capSet[strings.ToLower(strings.TrimSpace(c))] = true
	}
	// Always allow sysinfo if nothing else was requested.
	if len(capSet) == 0 {
		capSet["sysinfo"] = true
	}

	r := &Registry{
		opts:     opts,
		sessions: shell.NewSessionManager(opts.MaxSessions, opts.MaxOutputBytes),
		handlers: make(map[string]ToolHandler),
	}

	addTool := func(rt RegisteredTool) {
		if opts.ReadOnly {
			if rt.Spec.Annotations == nil || !rt.Spec.Annotations.ReadOnlyHint {
				return
			}
		}
		r.specs = append(r.specs, rt.Spec)
		r.handlers[rt.Spec.Name] = rt.Handler
	}

	// 1. sysinfo capability
	if capSet["sysinfo"] {
		r.enabledCaps = append(r.enabledCaps, "sysinfo")
		addTool(r.buildSysInfoTool())
	}

	// 2. shell capability (requires at least one detected shell)
	hasShell := len(opts.HostEnv.Shells) > 0
	if capSet["shell"] && hasShell && !opts.ReadOnly {
		r.enabledCaps = append(r.enabledCaps, "shell")
		addTool(r.buildExecCommandTool())
	}

	// 3. persistent session capability (depends on detected shells and non-readonly mode)
	if capSet["session"] && hasShell && !opts.ReadOnly {
		before := len(r.specs)
		for _, rt := range r.buildSessionTools() {
			addTool(rt)
		}
		if len(r.specs) > before {
			r.enabledCaps = append(r.enabledCaps, "session")
		}
	}

	// 4. fs capability (pure Go AI-native file primitives)
	if capSet["fs"] {
		before := len(r.specs)
		for _, rt := range r.buildFSTools() {
			addTool(rt)
		}
		if len(r.specs) > before {
			r.enabledCaps = append(r.enabledCaps, "fs")
		}
	}

	// Guarantee at least sysinfo is registered so registration never fails with 0 tools.
	if len(r.specs) == 0 {
		r.enabledCaps = append(r.enabledCaps, "sysinfo")
		rt := r.buildSysInfoTool()
		r.specs = append(r.specs, rt.Spec)
		r.handlers[rt.Spec.Name] = rt.Handler
	}

	return r, nil
}

// ToolSpecs returns the dynamically generated MCP ToolSpec slice to report to the server.
func (r *Registry) ToolSpecs() []protocol.ToolSpec {
	out := make([]protocol.ToolSpec, len(r.specs))
	copy(out, r.specs)
	return out
}

// EnabledCaps returns the list of active capability module names.
func (r *Registry) EnabledCaps() []string {
	out := make([]string, len(r.enabledCaps))
	copy(out, r.enabledCaps)
	return out
}

// Dispatch invokes a registered tool by name.
func (r *Registry) Dispatch(ctx context.Context, toolName string, args json.RawMessage) protocol.ToolResultPayload {
	h, ok := r.handlers[toolName]
	if !ok {
		return ErrorResult(fmt.Sprintf("tool %q is not enabled on this agent", toolName))
	}
	return h(ctx, args)
}

// ActiveSessionsCount returns the count of alive persistent shell sessions.
func (r *Registry) ActiveSessionsCount() int {
	return r.sessions.Count()
}

// Close releases all persistent shell sessions.
func (r *Registry) Close() {
	r.sessions.CloseAll()
}

// TextResult constructs a successful plain-text MCP tool result.
func TextResult(text string) protocol.ToolResultPayload {
	return protocol.ToolResultPayload{
		Content: []protocol.ContentBlock{{Type: "text", Text: text}},
	}
}

// JSONResult serializes v as indented JSON inside an MCP text block.
func JSONResult(v any) protocol.ToolResultPayload {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ErrorResult("marshal result: " + err.Error())
	}
	return TextResult(string(b))
}

// ErrorResult constructs an MCP error tool result.
func ErrorResult(msg string) protocol.ToolResultPayload {
	return protocol.ToolResultPayload{
		IsError: true,
		Content: []protocol.ContentBlock{{Type: "text", Text: msg}},
	}
}

func mustSchema(obj map[string]any) json.RawMessage {
	b, err := json.Marshal(obj)
	if err != nil {
		panic("invalid tool schema: " + err.Error())
	}
	return json.RawMessage(b)
}
