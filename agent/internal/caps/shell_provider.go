package caps

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/agent/internal/shell"
	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

func (r *Registry) describeAvailableShells() string {
	parts := make([]string, 0, len(r.opts.HostEnv.Shells))
	for _, sh := range r.opts.HostEnv.Shells {
		item := sh.Name
		if sh.Version != "" {
			item += " (" + sh.Version + ")"
		}
		if sh.Default {
			item += " [default]"
		}
		parts = append(parts, item)
	}
	return strings.Join(parts, ", ")
}

func (r *Registry) buildExecCommandTool() RegisteredTool {
	shellNames := r.opts.HostEnv.ShellNames()
	desc := fmt.Sprintf(
		"Execute a one-shot command or multi-line script on the remote %s/%s host. Default shell: %s. Detected shells: %s.",
		r.opts.HostEnv.OS,
		r.opts.HostEnv.Arch,
		r.opts.HostEnv.DefaultShell,
		r.describeAvailableShells(),
	)

	schema := mustSchema(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command": map[string]any{
				"type":        "string",
				"description": "Command or multi-line script to execute.",
			},
			"shell": map[string]any{
				"type":        "string",
				"enum":        shellNames,
				"description": fmt.Sprintf("Target shell to use (defaults to %q).", r.opts.HostEnv.DefaultShell),
			},
			"workdir": map[string]any{
				"type":        "string",
				"description": "Optional working directory for the command.",
			},
			"timeout_seconds": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"maximum":     300,
				"default":     30,
				"description": "Execution timeout in seconds (1..300, default 30).",
			},
			"env": map[string]any{
				"type":                 "object",
				"additionalProperties": map[string]any{"type": "string"},
				"description":          "Optional additional environment variables.",
			},
		},
		"required": []string{"command"},
	})

	return RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "exec_command",
			Description: desc,
			InputSchema: schema,
			Annotations: &protocol.ToolAnnotations{
				DestructiveHint: true,
				OpenWorldHint:   true,
			},
		},
		Handler: func(ctx context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				Command        string            `json:"command"`
				Shell          string            `json:"shell"`
				WorkDir        string            `json:"workdir"`
				TimeoutSeconds int               `json:"timeout_seconds"`
				Env            map[string]string `json:"env"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return ErrorResult("invalid arguments: " + err.Error())
			}
			if strings.TrimSpace(args.Command) == "" {
				return ErrorResult("command is required")
			}
			sh, ok := r.opts.HostEnv.FindShell(args.Shell)
			if !ok {
				return ErrorResult(fmt.Sprintf("shell %q is not available on this host (available: %v)", args.Shell, r.opts.HostEnv.ShellNames()))
			}
			wd := args.WorkDir
			if wd == "" && r.opts.RootDir != "" {
				wd = r.opts.RootDir
			}
			if r.opts.RootDir != "" && wd != "" {
				resolved, err := r.resolvePath(wd)
				if err != nil {
					return ErrorResult(err.Error())
				}
				wd = resolved
			}

			timeout := shell.DefaultTimeout
			if args.TimeoutSeconds > 0 {
				timeout = time.Duration(args.TimeoutSeconds) * time.Second
			}

			res, err := shell.ExecOneShot(ctx, shell.ExecOptions{
				Shell:          sh,
				Command:        args.Command,
				WorkDir:        wd,
				Timeout:        timeout,
				ExtraEnv:       args.Env,
				MaxOutputBytes: r.opts.MaxOutputBytes,
			})
			if err != nil {
				return ErrorResult("exec failed: " + err.Error())
			}
			return JSONResult(res)
		},
	}
}

func (r *Registry) buildSessionTools() []RegisteredTool {
	shellNames := r.opts.HostEnv.ShellNames()

	startTool := RegisteredTool{
		Spec: protocol.ToolSpec{
			Name: "shell_start",
			Description: fmt.Sprintf(
				"Start a lightweight persistent pipe-based shell session on %s/%s (preserves working directory, variables, and loaded modules across shell_exec calls). Detected shells: %s.",
				r.opts.HostEnv.OS, r.opts.HostEnv.Arch, r.describeAvailableShells(),
			),
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"shell": map[string]any{
						"type":        "string",
						"enum":        shellNames,
						"description": fmt.Sprintf("Shell to launch (defaults to %q).", r.opts.HostEnv.DefaultShell),
					},
					"workdir": map[string]any{
						"type":        "string",
						"description": "Initial working directory (optional).",
					},
					"env": map[string]any{
						"type":                 "object",
						"additionalProperties": map[string]any{"type": "string"},
						"description":          "Optional environment variables for the session.",
					},
				},
			}),
			Annotations: &protocol.ToolAnnotations{
				DestructiveHint: true,
				OpenWorldHint:   true,
			},
		},
		Handler: func(ctx context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				Shell   string            `json:"shell"`
				WorkDir string            `json:"workdir"`
				Env     map[string]string `json:"env"`
			}
			if len(rawArgs) > 0 {
				if err := json.Unmarshal(rawArgs, &args); err != nil {
					return ErrorResult("invalid arguments: " + err.Error())
				}
			}
			sh, ok := r.opts.HostEnv.FindShell(args.Shell)
			if !ok {
				return ErrorResult(fmt.Sprintf("shell %q is not available on this host (available: %v)", args.Shell, r.opts.HostEnv.ShellNames()))
			}
			wd := args.WorkDir
			if wd == "" && r.opts.RootDir != "" {
				wd = r.opts.RootDir
			}
			if r.opts.RootDir != "" && wd != "" {
				resolved, err := r.resolvePath(wd)
				if err != nil {
					return ErrorResult(err.Error())
				}
				wd = resolved
			}

			info, err := r.sessions.Start(ctx, sh, wd, args.Env)
			if err != nil {
				return ErrorResult("start session failed: " + err.Error())
			}
			return JSONResult(info)
		},
	}

	execTool := RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "shell_exec",
			Description: "Execute a command inside an existing persistent shell session created by shell_start. Preserves directory and shell state. If the command times out, the session is terminated to prevent stream desynchronization.",
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Session ID returned by shell_start.",
					},
					"command": map[string]any{
						"type":        "string",
						"description": "Command or script to execute in the session.",
					},
					"timeout_seconds": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     300,
						"default":     30,
						"description": "Timeout in seconds (1..300, default 30).",
					},
				},
				"required": []string{"session_id", "command"},
			}),
			Annotations: &protocol.ToolAnnotations{
				DestructiveHint: true,
				OpenWorldHint:   true,
			},
		},
		Handler: func(ctx context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				SessionID      string `json:"session_id"`
				Command        string `json:"command"`
				TimeoutSeconds int    `json:"timeout_seconds"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return ErrorResult("invalid arguments: " + err.Error())
			}
			if strings.TrimSpace(args.SessionID) == "" || strings.TrimSpace(args.Command) == "" {
				return ErrorResult("session_id and command are required")
			}
			timeout := shell.DefaultTimeout
			if args.TimeoutSeconds > 0 {
				timeout = time.Duration(args.TimeoutSeconds) * time.Second
			}
			res, err := r.sessions.Exec(ctx, args.SessionID, args.Command, timeout)
			if err != nil {
				return ErrorResult("shell_exec failed: " + err.Error())
			}
			return JSONResult(res)
		},
	}

	listTool := RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "shell_list",
			Description: "List all active persistent shell sessions on this remote host.",
			InputSchema: mustSchema(map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			}),
			Annotations: &protocol.ToolAnnotations{
				ReadOnlyHint:   true,
				IdempotentHint: true,
			},
		},
		Handler: func(_ context.Context, _ json.RawMessage) protocol.ToolResultPayload {
			return JSONResult(map[string]any{
				"sessions": r.sessions.List(),
			})
		},
	}

	closeTool := RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "shell_close",
			Description: "Close a persistent shell session and terminate its process tree.",
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Session ID to close.",
					},
				},
				"required": []string{"session_id"},
			}),
			Annotations: &protocol.ToolAnnotations{
				DestructiveHint: true,
				IdempotentHint:  true,
			},
		},
		Handler: func(_ context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				SessionID string `json:"session_id"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return ErrorResult("invalid arguments: " + err.Error())
			}
			if strings.TrimSpace(args.SessionID) == "" {
				return ErrorResult("session_id is required")
			}
			if err := r.sessions.Close(args.SessionID); err != nil {
				return ErrorResult(err.Error())
			}
			return JSONResult(map[string]any{
				"closed":     true,
				"session_id": args.SessionID,
			})
		},
	}

	return []RegisteredTool{startTool, execTool, listTool, closeTool}
}
