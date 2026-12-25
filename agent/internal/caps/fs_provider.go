package caps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/JsonSong89/remote-mcp-hub/agent/internal/shell"
	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

const (
	maxReadLines      = 500
	maxGrepFileBytes  = 2 * 1024 * 1024
	defaultGrepMaxRes = 100
)

func (r *Registry) resolvePath(raw string) (string, error) {
	base := r.opts.RootDir
	if base == "" {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve working dir: %w", err)
		}
	}

	target := strings.TrimSpace(raw)
	if target == "" {
		target = base
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(base, target)
	}
	target = filepath.Clean(target)

	if r.opts.RootDir == "" {
		return target, nil
	}

	rootAbs, err := filepath.Abs(r.opts.RootDir)
	if err != nil {
		return "", fmt.Errorf("resolve root dir: %w", err)
	}
	if evalRoot, err := filepath.EvalSymlinks(rootAbs); err == nil {
		rootAbs = evalRoot
	}

	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	// Resolve existing symlinks on target or its nearest existing ancestor.
	evalTarget := resolveWithExistingAncestor(targetAbs)

	rel, err := filepath.Rel(rootAbs, evalTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("access denied: path %q escapes configured root %q", raw, rootAbs)
	}
	return evalTarget, nil
}

func resolveWithExistingAncestor(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	// Walk up until an existing directory is found so symlinks in parent dirs cannot bypass root.
	cur := path
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...)
		}
	}
}

func (r *Registry) buildFSTools() []RegisteredTool {
	return []RegisteredTool{
		r.buildReadFileTool(),
		r.buildWriteFileTool(),
		r.buildEditFileTool(),
		r.buildListDirTool(),
		r.buildGrepFilesTool(),
	}
}

func (r *Registry) buildReadFileTool() RegisteredTool {
	return RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "read_file",
			Description: "Read a text file from the remote host by line range (1-indexed, max 500 lines per call). Automatically handles UTF-8 and Windows ANSI codepages.",
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string", "description": "File path to read."},
					"start_line": map[string]any{"type": "integer", "minimum": 1, "default": 1, "description": "1-indexed start line (default 1)."},
					"end_line":   map[string]any{"type": "integer", "minimum": 1, "description": "1-indexed inclusive end line (default start_line + 199, max 500 lines)."},
				},
				"required": []string{"path"},
			}),
			Annotations: &protocol.ToolAnnotations{
				ReadOnlyHint:   true,
				IdempotentHint: true,
			},
		},
		Handler: func(_ context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				Path      string `json:"path"`
				StartLine int    `json:"start_line"`
				EndLine   int    `json:"end_line"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return ErrorResult("invalid arguments: " + err.Error())
			}
			if strings.TrimSpace(args.Path) == "" {
				return ErrorResult("path is required")
			}
			p, err := r.resolvePath(args.Path)
			if err != nil {
				return ErrorResult(err.Error())
			}
			info, err := os.Stat(p)
			if err != nil {
				return ErrorResult(err.Error())
			}
			if info.IsDir() {
				return ErrorResult("path is a directory; use list_dir instead")
			}
			if info.Size() > 10*1024*1024 {
				return ErrorResult("file exceeds 10 MB limit for read_file")
			}

			raw, err := os.ReadFile(p)
			if err != nil {
				return ErrorResult(err.Error())
			}
			if isLikelyBinary(raw) {
				return ErrorResult("file appears to be binary")
			}
			encoding := "utf-8"
			text := string(raw)
			if !utf8.Valid(raw) {
				encoding = "host-ansi"
				text = shell.DecodeHostOutput(raw)
			}

			lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
			totalLines := len(lines)
			start := args.StartLine
			if start < 1 {
				start = 1
			}
			end := args.EndLine
			if end < start {
				end = start + 199
			}
			if end-start+1 > maxReadLines {
				end = start + maxReadLines - 1
			}
			if end > totalLines {
				end = totalLines
			}

			var sb strings.Builder
			truncated := false
			if start <= totalLines {
				for i := start; i <= end; i++ {
					lineText := fmt.Sprintf("%d: %s\n", i, lines[i-1])
					if sb.Len()+len(lineText) > r.opts.MaxOutputBytes {
						truncated = true
						break
					}
					sb.WriteString(lineText)
				}
			}

			return JSONResult(map[string]any{
				"path":        p,
				"encoding":    encoding,
				"total_lines": totalLines,
				"start_line":  start,
				"end_line":    end,
				"truncated":   truncated || end < totalLines,
				"content":     sb.String(),
			})
		},
	}
}

func (r *Registry) buildWriteFileTool() RegisteredTool {
	return RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "write_file",
			Description: "Create or overwrite a text file on the remote host. Refuses to overwrite an existing file unless overwrite=true.",
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":        map[string]any{"type": "string", "description": "Destination file path."},
					"content":     map[string]any{"type": "string", "description": "Full text content to write."},
					"create_dirs": map[string]any{"type": "boolean", "default": true, "description": "Create missing parent directories (default true)."},
					"overwrite":   map[string]any{"type": "boolean", "default": false, "description": "Allow overwriting an existing file (default false)."},
				},
				"required": []string{"path", "content"},
			}),
			Annotations: &protocol.ToolAnnotations{
				DestructiveHint: true,
			},
		},
		Handler: func(_ context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				Path       string `json:"path"`
				Content    string `json:"content"`
				CreateDirs *bool  `json:"create_dirs"`
				Overwrite  bool   `json:"overwrite"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return ErrorResult("invalid arguments: " + err.Error())
			}
			if strings.TrimSpace(args.Path) == "" {
				return ErrorResult("path is required")
			}
			p, err := r.resolvePath(args.Path)
			if err != nil {
				return ErrorResult(err.Error())
			}
			if !args.Overwrite {
				if _, err := os.Stat(p); err == nil {
					return ErrorResult(fmt.Sprintf("file %q already exists (set overwrite=true to replace)", p))
				}
			}
			createDirs := true
			if args.CreateDirs != nil {
				createDirs = *args.CreateDirs
			}
			if createDirs {
				if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
					return ErrorResult("create parent dirs: " + err.Error())
				}
			}
			if err := os.WriteFile(p, []byte(args.Content), 0644); err != nil {
				return ErrorResult("write file: " + err.Error())
			}
			return JSONResult(map[string]any{
				"path":          p,
				"bytes_written": len(args.Content),
			})
		},
	}
}

func (r *Registry) buildEditFileTool() RegisteredTool {
	return RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "edit_file",
			Description: "Perform exact text search-and-replace in an existing file. Fails safely if old_text is not found, or if multiple matches exist while replace_all=false.",
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":        map[string]any{"type": "string", "description": "File path to edit."},
					"old_text":    map[string]any{"type": "string", "description": "Exact existing text to replace."},
					"new_text":    map[string]any{"type": "string", "description": "Replacement text."},
					"replace_all": map[string]any{"type": "boolean", "default": false, "description": "Replace all occurrences instead of requiring a unique match."},
				},
				"required": []string{"path", "old_text", "new_text"},
			}),
			Annotations: &protocol.ToolAnnotations{
				DestructiveHint: true,
			},
		},
		Handler: func(_ context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				Path       string `json:"path"`
				OldText    string `json:"old_text"`
				NewText    string `json:"new_text"`
				ReplaceAll bool   `json:"replace_all"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return ErrorResult("invalid arguments: " + err.Error())
			}
			if strings.TrimSpace(args.Path) == "" || args.OldText == "" {
				return ErrorResult("path and non-empty old_text are required")
			}
			p, err := r.resolvePath(args.Path)
			if err != nil {
				return ErrorResult(err.Error())
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return ErrorResult(err.Error())
			}
			content := string(raw)
			count := strings.Count(content, args.OldText)
			if count == 0 {
				return ErrorResult("old_text not found in file")
			}
			if count > 1 && !args.ReplaceAll {
				return ErrorResult(fmt.Sprintf("old_text matched %d times; provide more surrounding context or set replace_all=true", count))
			}

			var updated string
			replaced := 1
			if args.ReplaceAll {
				updated = strings.ReplaceAll(content, args.OldText, args.NewText)
				replaced = count
			} else {
				updated = strings.Replace(content, args.OldText, args.NewText, 1)
			}

			if err := os.WriteFile(p, []byte(updated), 0644); err != nil {
				return ErrorResult("write edited file: " + err.Error())
			}
			return JSONResult(map[string]any{
				"path":         p,
				"replacements": replaced,
			})
		},
	}
}

func (r *Registry) buildListDirTool() RegisteredTool {
	return RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "list_dir",
			Description: "List files and directories on the remote host up to a bounded depth and entry count.",
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":           map[string]any{"type": "string", "description": "Directory path (defaults to current working directory or root)."},
					"max_depth":      map[string]any{"type": "integer", "minimum": 1, "maximum": 5, "default": 2},
					"include_hidden": map[string]any{"type": "boolean", "default": false},
					"max_entries":    map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "default": 200},
				},
			}),
			Annotations: &protocol.ToolAnnotations{
				ReadOnlyHint:   true,
				IdempotentHint: true,
			},
		},
		Handler: func(_ context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				Path          string `json:"path"`
				MaxDepth      int    `json:"max_depth"`
				IncludeHidden bool   `json:"include_hidden"`
				MaxEntries    int    `json:"max_entries"`
			}
			if len(rawArgs) > 0 {
				if err := json.Unmarshal(rawArgs, &args); err != nil {
					return ErrorResult("invalid arguments: " + err.Error())
				}
			}
			if args.MaxDepth <= 0 {
				args.MaxDepth = 2
			}
			if args.MaxDepth > 5 {
				args.MaxDepth = 5
			}
			if args.MaxEntries <= 0 {
				args.MaxEntries = 200
			}
			if args.MaxEntries > 1000 {
				args.MaxEntries = 1000
			}

			rootPath, err := r.resolvePath(args.Path)
			if err != nil {
				return ErrorResult(err.Error())
			}

			type entry struct {
				Path  string `json:"path"`
				IsDir bool   `json:"is_dir"`
				Size  int64  `json:"size,omitempty"`
			}
			var entries []entry
			truncated := false

			err = filepath.WalkDir(rootPath, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return nil
				}
				if p == rootPath {
					return nil
				}
				rel, err := filepath.Rel(rootPath, p)
				if err != nil {
					return nil
				}
				depth := strings.Count(rel, string(filepath.Separator)) + 1
				name := d.Name()
				if !args.IncludeHidden && strings.HasPrefix(name, ".") {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if len(entries) >= args.MaxEntries {
					truncated = true
					return fs.SkipAll
				}
				var size int64
				if !d.IsDir() {
					if info, err := d.Info(); err == nil {
						size = info.Size()
					}
				}
				entries = append(entries, entry{
					Path:  filepath.ToSlash(rel),
					IsDir: d.IsDir(),
					Size:  size,
				})
				if d.IsDir() && depth >= args.MaxDepth {
					return filepath.SkipDir
				}
				return nil
			})
			if err != nil {
				return ErrorResult(err.Error())
			}

			return JSONResult(map[string]any{
				"root":      rootPath,
				"entries":   entries,
				"truncated": truncated,
			})
		},
	}
}

func (r *Registry) buildGrepFilesTool() RegisteredTool {
	return RegisteredTool{
		Spec: protocol.ToolSpec{
			Name:        "grep_files",
			Description: "Search text or regular expression patterns across files on the remote host (pure Go, no external grep/ripgrep required). Automatically skips binary files and files larger than 2 MB.",
			InputSchema: mustSchema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern":        map[string]any{"type": "string", "description": "Regex or literal search pattern."},
					"path":           map[string]any{"type": "string", "description": "File or directory to search (defaults to current working directory or root)."},
					"glob":           map[string]any{"type": "string", "description": "Optional filename glob filter (e.g. '*.ps1', '*.conf')."},
					"fixed_string":   map[string]any{"type": "boolean", "default": false, "description": "Treat pattern as a literal string instead of regex."},
					"case_sensitive": map[string]any{"type": "boolean", "default": true, "description": "Case-sensitive search (default true)."},
					"max_results":    map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "default": 100},
				},
				"required": []string{"pattern"},
			}),
			Annotations: &protocol.ToolAnnotations{
				ReadOnlyHint:   true,
				IdempotentHint: true,
			},
		},
		Handler: func(ctx context.Context, rawArgs json.RawMessage) protocol.ToolResultPayload {
			var args struct {
				Pattern       string `json:"pattern"`
				Path          string `json:"path"`
				Glob          string `json:"glob"`
				FixedString   bool   `json:"fixed_string"`
				CaseSensitive *bool  `json:"case_sensitive"`
				MaxResults    int    `json:"max_results"`
			}
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return ErrorResult("invalid arguments: " + err.Error())
			}
			if args.Pattern == "" {
				return ErrorResult("pattern is required")
			}
			caseSensitive := true
			if args.CaseSensitive != nil {
				caseSensitive = *args.CaseSensitive
			}
			maxRes := args.MaxResults
			if maxRes <= 0 {
				maxRes = defaultGrepMaxRes
			}
			if maxRes > 500 {
				maxRes = 500
			}

			expr := args.Pattern
			if args.FixedString {
				expr = regexp.QuoteMeta(expr)
			}
			if !caseSensitive {
				expr = "(?i)" + expr
			}
			re, err := regexp.Compile(expr)
			if err != nil {
				return ErrorResult("invalid regex pattern: " + err.Error())
			}

			searchRoot, err := r.resolvePath(args.Path)
			if err != nil {
				return ErrorResult(err.Error())
			}

			type match struct {
				File string `json:"file"`
				Line int    `json:"line"`
				Text string `json:"text"`
			}
			var matches []match
			truncated := false

			err = filepath.WalkDir(searchRoot, func(p string, d fs.DirEntry, walkErr error) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if walkErr != nil {
					return nil
				}
				if d.IsDir() {
					if d.Name() == ".git" || d.Name() == "node_modules" {
						return filepath.SkipDir
					}
					return nil
				}
				if args.Glob != "" {
					ok, err := filepath.Match(args.Glob, d.Name())
					if err != nil || !ok {
						return nil
					}
				}
				info, err := d.Info()
				if err != nil || info.Size() > maxGrepFileBytes {
					return nil
				}
				raw, err := os.ReadFile(p)
				if err != nil || isLikelyBinary(raw) {
					return nil
				}
				text := string(raw)
				if !utf8.Valid(raw) {
					text = shell.DecodeHostOutput(raw)
				}
				rel, err := filepath.Rel(searchRoot, p)
				if err != nil || rel == "." {
					rel = filepath.Base(p)
				}
				lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
				for idx, line := range lines {
					if re.MatchString(line) {
						snippet := line
						if len(snippet) > 300 {
							snippet = snippet[:300] + "..."
						}
						matches = append(matches, match{
							File: filepath.ToSlash(rel),
							Line: idx + 1,
							Text: snippet,
						})
						if len(matches) >= maxRes {
							truncated = true
							return fs.SkipAll
						}
					}
				}
				return nil
			})
			if err != nil {
				return ErrorResult(err.Error())
			}

			return JSONResult(map[string]any{
				"root":      searchRoot,
				"matches":   matches,
				"truncated": truncated,
			})
		},
	}
}

func isLikelyBinary(data []byte) bool {
	n := len(data)
	if n > 512 {
		n = 512
	}
	return bytes.IndexByte(data[:n], 0) >= 0
}
