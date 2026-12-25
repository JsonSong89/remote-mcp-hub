package caps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JsonSong89/remote-mcp-hub/agent/internal/env"
)

func TestCapabilityFilteringAndDynamicSchema(t *testing.T) {
	host, err := env.Detect(nil, "")
	if err != nil {
		t.Fatalf("Detect failed: %v", err)
	}

	// Full capabilities
	full, err := NewRegistry(Options{
		HostEnv:     host,
		Username:    "admin",
		EnabledCaps: []string{"sysinfo", "shell", "session", "fs"},
	})
	if err != nil {
		t.Fatalf("NewRegistry full failed: %v", err)
	}
	defer full.Close()

	var execSchema map[string]any
	for _, spec := range full.ToolSpecs() {
		if spec.Name == "exec_command" {
			if err := json.Unmarshal(spec.InputSchema, &execSchema); err != nil {
				t.Fatalf("unmarshal exec_command schema: %v", err)
			}
		}
	}
	if execSchema == nil {
		t.Fatal("expected exec_command in full capabilities")
	}
	props := execSchema["properties"].(map[string]any)
	shellProp := props["shell"].(map[string]any)
	enumSlice := shellProp["enum"].([]any)
	if len(enumSlice) != len(host.Shells) {
		t.Fatalf("expected %d shells in enum, got %d", len(host.Shells), len(enumSlice))
	}

	// ReadOnly mode must strip write/exec tools
	ro, err := NewRegistry(Options{
		HostEnv:     host,
		Username:    "auditor",
		EnabledCaps: []string{"sysinfo", "shell", "session", "fs"},
		ReadOnly:    true,
	})
	if err != nil {
		t.Fatalf("NewRegistry readonly failed: %v", err)
	}
	defer ro.Close()

	for _, spec := range ro.ToolSpecs() {
		if spec.Name == "exec_command" || spec.Name == "write_file" || spec.Name == "edit_file" || spec.Name == "shell_start" {
			t.Fatalf("non-readonly tool %q leaked in readonly mode", spec.Name)
		}
	}
}

func TestFSToolsAndRootSandbox(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("top-secret"), 0600); err != nil {
		t.Fatal(err)
	}

	host, err := env.Detect(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := NewRegistry(Options{
		HostEnv:     host,
		Username:    "ops",
		EnabledCaps: []string{"sysinfo", "fs"},
		RootDir:     root,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	ctx := context.Background()

	// write_file
	res := reg.Dispatch(ctx, "write_file", json.RawMessage(`{"path":"sub/hello.txt","content":"line1\nhello world\nline3\n"}`))
	if res.IsError {
		t.Fatalf("write_file failed: %+v", res)
	}

	// overwrite=false must reject second write
	res = reg.Dispatch(ctx, "write_file", json.RawMessage(`{"path":"sub/hello.txt","content":"overwrite"}`))
	if !res.IsError {
		t.Fatal("expected error when overwrite=false on existing file")
	}

	// edit_file
	res = reg.Dispatch(ctx, "edit_file", json.RawMessage(`{"path":"sub/hello.txt","old_text":"hello world","new_text":"hello remote-mcp"}`))
	if res.IsError {
		t.Fatalf("edit_file failed: %+v", res)
	}

	// read_file
	res = reg.Dispatch(ctx, "read_file", json.RawMessage(`{"path":"sub/hello.txt","start_line":1,"end_line":10}`))
	if res.IsError || !strings.Contains(res.Content[0].Text, "hello remote-mcp") {
		t.Fatalf("read_file unexpected: %+v", res)
	}

	// grep_files
	res = reg.Dispatch(ctx, "grep_files", json.RawMessage(`{"pattern":"remote-mcp","glob":"*.txt"}`))
	if res.IsError || !strings.Contains(res.Content[0].Text, "sub/hello.txt") {
		t.Fatalf("grep_files unexpected: %+v", res)
	}

	// Path traversal must be blocked
	res = reg.Dispatch(ctx, "read_file", json.RawMessage(`{"path":"../outside.txt"}`))
	if !res.IsError || !strings.Contains(res.Content[0].Text, "escapes configured root") {
		t.Fatalf("expected sandbox escape error, got: %+v", res)
	}
	absPayload, _ := json.Marshal(map[string]string{"path": outside})
	res = reg.Dispatch(ctx, "read_file", absPayload)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "escapes configured root") {
		t.Fatalf("expected absolute path escape error, got: %+v", res)
	}
}
