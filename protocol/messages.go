package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	ProtocolVersion = "1"

	MsgRegister    = "register"
	MsgRegisterAck = "register_ack"
	MsgToolCall    = "tool_call"
	MsgToolResult  = "tool_result"
	MsgHeartbeat   = "heartbeat"
	MsgDisconnect  = "disconnect"

	MinUUIDLen         = 8
	MaxUUIDLen         = 128
	MaxDisplayNameLen  = 64
	MaxUsernameLen     = 64
	MaxToolsPerAgent   = 64
	MaxToolSchemaBytes = 16 * 1024
	MaxToolDescBytes   = 2048

	ShellFamilyPowerShell = "powershell"
	ShellFamilyCmd        = "cmd"
	ShellFamilyPosix      = "posix"
)

// Envelope is the top-level JSON frame sent over the agent WebSocket connection.
type Envelope struct {
	Type    string          `json:"type"`
	ReqID   string          `json:"req_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// ShellInfo describes a shell discovered on the remote host.
type ShellInfo struct {
	Name    string `json:"name"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Family  string `json:"family"`
	Default bool   `json:"default,omitempty"`
}

// ToolAnnotations mirrors MCP tool hint metadata.
type ToolAnnotations struct {
	ReadOnlyHint    bool `json:"read_only_hint,omitempty"`
	DestructiveHint bool `json:"destructive_hint,omitempty"`
	IdempotentHint  bool `json:"idempotent_hint,omitempty"`
	OpenWorldHint   bool `json:"open_world_hint,omitempty"`
}

// ToolSpec defines a single dynamic MCP tool reported by an agent.
type ToolSpec struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema json.RawMessage  `json:"input_schema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// RegisterPayload is sent by an agent immediately after opening the WebSocket.
type RegisterPayload struct {
	ProtocolVersion string      `json:"protocol_version"`
	UUID            string      `json:"uuid"`
	InstanceID      string      `json:"instance_id"`
	ReconnectSeq    uint64      `json:"reconnect_seq"`
	Username        string      `json:"username"`
	DisplayName     string      `json:"display_name,omitempty"`
	OS              string      `json:"os"`
	Arch            string      `json:"arch"`
	Hostname        string      `json:"hostname,omitempty"`
	DefaultShell    string      `json:"default_shell,omitempty"`
	Shells          []ShellInfo `json:"shells,omitempty"`
	Capabilities    []string    `json:"capabilities"`
	ReadOnly        bool        `json:"readonly"`
	Tools           []ToolSpec  `json:"tools"`
	AgentVersion    string      `json:"agent_version"`
}

// RegisterAckPayload is returned by the server in response to RegisterPayload.
type RegisterAckPayload struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error,omitempty"`
	ConnID       string `json:"conn_id,omitempty"`
	DisplayLabel string `json:"display_label,omitempty"`
}

// ToolCallPayload forwards an MCP tools/call invocation to the agent.
type ToolCallPayload struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// ContentBlock represents an MCP tool result content block.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// ToolResultPayload returns the MCP tool execution result to the server.
type ToolResultPayload struct {
	Content   []ContentBlock `json:"content"`
	IsError   bool           `json:"is_error,omitempty"`
	Duplicate bool           `json:"duplicate,omitempty"`
}

// HeartbeatPayload carries lightweight liveness metadata from agent to server.
type HeartbeatPayload struct {
	ActiveSessions int `json:"active_sessions"`
}

// MarshalEnvelope serializes a typed payload inside an Envelope.
func MarshalEnvelope(msgType, reqID string, payload any) ([]byte, error) {
	var raw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal payload: %w", err)
		}
		raw = b
	}
	return json.Marshal(Envelope{
		Type:    msgType,
		ReqID:   reqID,
		Payload: raw,
	})
}

// UnmarshalPayload decodes an Envelope's payload into dst.
func UnmarshalPayload(env Envelope, dst any) error {
	if len(env.Payload) == 0 {
		return errors.New("empty payload")
	}
	return json.Unmarshal(env.Payload, dst)
}

// ValidateUUIDToken checks that a UUID/auth token is URL-safe and within bounds.
func ValidateUUIDToken(token string) error {
	if len(token) < MinUUIDLen || len(token) > MaxUUIDLen {
		return fmt.Errorf("uuid length must be between %d and %d characters", MinUUIDLen, MaxUUIDLen)
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_'
		if !valid {
			return fmt.Errorf("uuid contains invalid character %q (allowed: A-Z, a-z, 0-9, '-', '_')", c)
		}
	}
	return nil
}

// MaskUUID returns a redacted representation revealing only the last 4 characters.
func MaskUUID(uuid string) string {
	if len(uuid) <= 4 {
		return "****"
	}
	return "****" + uuid[len(uuid)-4:]
}

// ComputeDisplayLabel returns the safe public display name for an agent.
// If displayName is non-empty after trimming, it is returned (capped to MaxDisplayNameLen);
// otherwise MaskUUID(uuid) is returned.
func ComputeDisplayLabel(displayName, uuid string) (string, bool) {
	trimmed := strings.TrimSpace(displayName)
	if trimmed != "" {
		runes := []rune(trimmed)
		if len(runes) > MaxDisplayNameLen {
			trimmed = string(runes[:MaxDisplayNameLen])
		}
		return trimmed, true
	}
	return MaskUUID(uuid), false
}

// SanitizeUsername trims and bounds a username for public display.
func SanitizeUsername(username string) string {
	trimmed := strings.TrimSpace(username)
	if trimmed == "" {
		return "unknown"
	}
	runes := []rune(trimmed)
	if len(runes) > MaxUsernameLen {
		return string(runes[:MaxUsernameLen])
	}
	return trimmed
}

// ValidateToolName checks that an MCP tool name follows [a-z][a-z0-9_-]{0,63}.
func ValidateToolName(name string) error {
	if len(name) == 0 || len(name) > 64 {
		return fmt.Errorf("tool name length must be 1..64")
	}
	if name[0] < 'a' || name[0] > 'z' {
		return fmt.Errorf("tool name %q must start with a lowercase letter", name)
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		valid := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !valid {
			return fmt.Errorf("tool name %q contains invalid character %q", name, c)
		}
	}
	return nil
}

// ValidateToolSpecs validates a slice of ToolSpecs reported by an agent.
func ValidateToolSpecs(tools []ToolSpec) error {
	if len(tools) == 0 {
		return errors.New("agent must register at least one tool")
	}
	if len(tools) > MaxToolsPerAgent {
		return fmt.Errorf("too many tools: %d (max %d)", len(tools), MaxToolsPerAgent)
	}
	seen := make(map[string]struct{}, len(tools))
	for _, t := range tools {
		if err := ValidateToolName(t.Name); err != nil {
			return err
		}
		if _, dup := seen[t.Name]; dup {
			return fmt.Errorf("duplicate tool name %q", t.Name)
		}
		seen[t.Name] = struct{}{}

		if len(t.Description) > MaxToolDescBytes {
			return fmt.Errorf("tool %q description exceeds %d bytes", t.Name, MaxToolDescBytes)
		}
		if len(t.InputSchema) == 0 || len(t.InputSchema) > MaxToolSchemaBytes {
			return fmt.Errorf("tool %q input_schema size must be 1..%d bytes", t.Name, MaxToolSchemaBytes)
		}
		var schemaObj map[string]any
		if err := json.Unmarshal(t.InputSchema, &schemaObj); err != nil {
			return fmt.Errorf("tool %q has invalid input_schema JSON: %w", t.Name, err)
		}
		typ, _ := schemaObj["type"].(string)
		if typ != "object" {
			return fmt.Errorf("tool %q input_schema must have type \"object\"", t.Name)
		}
	}
	return nil
}
