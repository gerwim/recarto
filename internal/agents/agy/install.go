// Package agy integrates Recarto with Antigravity CLI (agy).
package agy

import (
	"reflect"
	"runtime"
	"strings"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/features"
)

var goos = runtime.GOOS // indirected for cross-platform unit tests

type coreTool struct {
	name     string
	feature  *features.Feature
	coreOnly bool
}

var coreTools = []coreTool{
	{"recall_memory", features.MemoryTools, false},
	{"get_memory", features.MemoryTools, true},
	{"record_memory", features.MemoryTools, false},
	{"record_bug", features.MemoryTools, false},
	{"get_task_context", features.GraphTools, false},
	{"search_graph", features.GraphTools, false},
	{"search_content", features.GraphTools, false},
	{"get_code_snippet", features.GraphTools, false},
}

// Install configures Recarto for Antigravity CLI at the given scope. It is
// idempotent: mcp_config.json, hooks.json, and the instructions block are
// merged or updated in place while preserving unrelated user configuration.
func Install(p agents.Paths, binary string) (agents.InstallResult, error) {
	res := agents.InstallResult{Agent: "agy"}

	var mcpPath, hookPath, docPath string
	switch p.Scope {
	case agents.ScopeUser:
		mcpPath = p.UserFile(".gemini", "config", "mcp_config.json")
		hookPath = p.UserFile(".gemini", "config", "hooks.json")
		docPath = p.UserFile(".gemini", "AGENTS.md")
	default:
		mcpPath = p.RepoFile(".agents", "mcp_config.json")
		hookPath = p.RepoFile(".agents", "hooks.json")
		docPath = p.RepoFile("AGENTS.md")
	}

	f := features.Load()

	mcpDoc, err := agents.ReadJSONObject(mcpPath)
	if err != nil {
		return res, err
	}
	if ensureMCPServer(mcpDoc, binary, f, p) {
		if err := agents.WriteJSONObject(mcpPath, mcpDoc); err != nil {
			return res, err
		}
		res.MCP = "configured"
	} else {
		res.MCP = "already present"
	}

	hookDoc, err := agents.ReadJSONObject(hookPath)
	if err != nil {
		return res, err
	}
	hookStatus, hooksChanged := syncHooks(hookDoc, binary, p)
	if hooksChanged {
		if err := agents.WriteJSONObject(hookPath, hookDoc); err != nil {
			return res, err
		}
	}
	res.Hooks = hookStatus

	if err := p.WriteInstructions(docPath, f); err != nil {
		return res, err
	}
	res.Docs = "written"
	return res, nil
}

// ensureMCPServer keeps mcpServers.recarto current with binary, args, and the
// eager flags for enabled core tools while preserving unrelated keys.
func ensureMCPServer(doc map[string]any, binary string, f features.Set, p agents.Paths) bool {
	servers, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		servers = map[string]any{}
		doc["mcpServers"] = servers
	}
	rec, ok := servers["recarto"].(map[string]any)
	if !ok {
		rec = map[string]any{
			"command": binary,
			"args":    p.ServeArgs(),
		}
		servers["recarto"] = rec
		syncCoreTools(rec, f, p.Core, p.TaskOnly)
		return true
	}

	changed := false
	if rec["command"] != binary {
		rec["command"] = binary
		changed = true
	}
	if !reflect.DeepEqual(rec["args"], p.ServeArgs()) {
		rec["args"] = p.ServeArgs()
		changed = true
	}
	if syncCoreTools(rec, f, p.Core, p.TaskOnly) {
		changed = true
	}
	return changed
}

// syncCoreTools updates rec["tools"] for the core tools according to f,
// preserving any custom user entries or extra per-tool keys.
func syncCoreTools(rec map[string]any, f features.Set, core, taskOnly bool) bool {
	rawTools, hasTools := rec["tools"]
	tools, ok := rawTools.(map[string]any)
	hadWrongType := hasTools && !ok
	if !ok {
		tools = map[string]any{}
	}

	changed := hadWrongType
	for _, ct := range coreTools {
		if f.On(ct.feature) && (!taskOnly || ct.name == "get_task_context") && (!ct.coreOnly || core) {
			entry, ok := tools[ct.name].(map[string]any)
			if !ok {
				tools[ct.name] = map[string]any{"eager": true}
				changed = true
				continue
			}
			if v, ok := entry["eager"].(bool); !ok || !v {
				entry["eager"] = true
				changed = true
			}
			continue
		}
		entry, ok := tools[ct.name].(map[string]any)
		if !ok {
			if _, exists := tools[ct.name]; exists {
				delete(tools, ct.name)
				changed = true
			}
			continue
		}
		if _, exists := entry["eager"]; exists {
			delete(entry, "eager")
			changed = true
		}
		if len(entry) == 0 {
			delete(tools, ct.name)
			changed = true
		}
	}

	if len(tools) == 0 {
		if hasTools {
			delete(rec, "tools")
			changed = true
		}
		return changed
	}
	if !hasTools || hadWrongType {
		rec["tools"] = tools
		changed = true
	}
	return changed
}

// syncHooks merges Recarto's hook definitions under doc["recarto"] while
// preserving unrelated top-level entries and any existing recarto.enabled flag.
func syncHooks(doc map[string]any, binary string, p agents.Paths) (string, bool) {
	command := func(event string) map[string]any {
		return map[string]any{"type": "command", "command": hookCommand(binary, event, p)}
	}
	desired := map[string]any{
		"SessionStart": []any{
			command("session-start"),
		},
		"PostToolUse": []any{
			map[string]any{
				"matcher": "read_file",
				"hooks":   []any{command("post-read")},
			},
			map[string]any{
				"matcher": "edit_file|write_file",
				"hooks":   []any{command("post-edit")},
			},
			map[string]any{
				"matcher": "run_command",
				"hooks":   []any{command("shell")},
			},
		},
		"PreInvocation": []any{
			command("pre-invocation"),
		},
		"Stop": []any{
			command("stop"),
		},
	}

	if existing, ok := doc["recarto"].(map[string]any); ok {
		if enabled, hasEnabled := existing["enabled"]; hasEnabled {
			desired["enabled"] = enabled
		}
		if reflect.DeepEqual(existing, desired) {
			return "already present", false
		}
	}

	doc["recarto"] = desired
	return "installed 6", true
}

func hookCommand(binary, event string, p agents.Paths) string {
	args := " hook " + event + " " + strings.Join(p.HookFlags("agy"), " ")
	if goos == "windows" {
		return cmdQuote(binary) + args
	}
	return shQuote(binary) + args
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cmdQuote prefixes `call` so cmd /c never strips outer quotes when binary
// contains spaces or parentheses (e.g. C:\Program Files (x86)\...).
func cmdQuote(s string) string {
	return `call "` + s + `"`
}
