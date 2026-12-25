package caps

import (
	"context"
	"encoding/json"
	"os"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

func (r *Registry) buildSysInfoTool() RegisteredTool {
	schema := mustSchema(map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	})

	return RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "get_system_info",
			Description: "Return remote host OS, architecture, hostname, user, working directory, detected shells (with paths and versions), enabled capability modules, and active persistent shell session count.",
			InputSchema: schema,
			Annotations: &protocol.ToolAnnotations{
				ReadOnlyHint:   true,
				IdempotentHint: true,
			},
		},
		Handler: func(_ context.Context, _ json.RawMessage) protocol.ToolResultPayload {
			wd, _ := os.Getwd()
			toolNames := make([]string, 0, len(r.specs))
			for _, s := range r.specs {
				toolNames = append(toolNames, s.Name)
			}
			return JSONResult(map[string]any{
				"os":              r.opts.HostEnv.OS,
				"arch":            r.opts.HostEnv.Arch,
				"hostname":        r.opts.HostEnv.Hostname,
				"username":        r.opts.Username,
				"display_name":    r.opts.DisplayName,
				"workdir":         wd,
				"root_dir":        r.opts.RootDir,
				"default_shell":   r.opts.HostEnv.DefaultShell,
				"shells":          r.opts.HostEnv.Shells,
				"capabilities":    r.EnabledCaps(),
				"readonly":        r.opts.ReadOnly,
				"tools":           toolNames,
				"active_sessions": r.sessions.Count(),
			})
		},
	}
}
