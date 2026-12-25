package cli

import (
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/agents/agy"
	"github.com/gerwim/recarto/internal/agents/claudecode"
	"github.com/gerwim/recarto/internal/agents/copilot"
	"github.com/gerwim/recarto/internal/agents/opencode"
	"github.com/gerwim/recarto/internal/features"
)

// Init configures Recarto integration for one or more agents. With no --agent it
// auto-detects installed agents (falling back to claude); --scope chooses repo
// (default) or user. It registers the recarto binary as `binary` and is idempotent.
func Init(out io.Writer, dir, binary string, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(out)
	agentList := fs.String("agent", "", "comma list: claude,opencode,copilot,agy (default: auto-detect)")
	scopeStr := fs.String("scope", "", "user|repo (default: repo)")
	core := fs.Bool("core", false, "offer the compact 8-tool core catalogue to save schema tokens")
	taskOnly := fs.Bool("task-only", false, "offer just get_task_context for clients with native file tools")
	if helped, err := parseFlags(fs, args); helped || err != nil {
		return err
	}
	if *core && *taskOnly {
		return fmt.Errorf("init: --core and --task-only are mutually exclusive")
	}

	selected := normalizeAgents(splitCSV(*agentList))
	if len(selected) == 0 {
		selected = agents.Detect()
		if len(selected) == 0 {
			selected = []string{"claude"} // sensible fallback when nothing detected
		}
	}

	var scope agents.Scope
	switch *scopeStr {
	case "user":
		scope = agents.ScopeUser
	case "repo", "":
		scope = agents.ScopeRepo
	default:
		return fmt.Errorf("init: invalid --scope %q (user|repo)", *scopeStr)
	}

	home, err := agents.HomeDir()
	if err != nil {
		return err
	}
	loaded := features.Load()
	if *taskOnly && !loaded.On(features.GraphTools) {
		return fmt.Errorf("init --task-only requires graph-tools")
	}
	if *core && !loaded.On(features.GraphTools) && !loaded.On(features.MemoryTools) {
		return fmt.Errorf("init --core requires graph-tools or memory-tools")
	}
	p := agents.Paths{Scope: scope, Dir: dir, Home: home, Core: *core, TaskOnly: *taskOnly}

	fmt.Fprintf(out, "recarto init (scope=%s, agents=%s)\n", scope, strings.Join(selected, ","))
	for _, name := range selected {
		res, err := installAgent(name, p, binary)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "  %-9s mcp:%s hooks:%s docs:%s\n", res.Agent, res.MCP, res.Hooks, res.Docs)
		if res.Agent == "claude" {
			if note := claudeCodeNote(); note != "" {
				if _, err := fmt.Fprintf(out, "  %s\n", note); err != nil {
					return err
				}
			}
		}
	}
	if !p.Core && !p.TaskOnly && (loaded.On(features.GraphTools) || loaded.On(features.MemoryTools)) &&
		(slices.Contains(selected, "opencode") || slices.Contains(selected, "copilot")) {
		if _, err := fmt.Fprintln(out, "  tip: pass --core to cut MCP schema tokens by ~57% on clients that load all tools up front"); err != nil {
			return err
		}
	}
	return nil
}

// claudeCodeNote is claudecode.VersionNote. A var so tests can fake the Claude Code found.
var claudeCodeNote = claudecode.VersionNote

// normalizeAgents maps aliases (antigravity -> agy) and deduplicates while
// preserving first-seen order.
func normalizeAgents(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, name := range list {
		if name == "antigravity" {
			name = "agy"
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// installAgent runs the installer for one agent host name.
func installAgent(name string, p agents.Paths, binary string) (agents.InstallResult, error) {
	switch name {
	case "claude", "claude-code":
		return claudecode.Install(p, binary)
	case "opencode":
		return opencode.Install(p, binary)
	case "copilot":
		return copilot.Install(p, binary)
	case "agy", "antigravity":
		return agy.Install(p, binary)
	}
	return agents.InstallResult{}, fmt.Errorf("init: unknown agent %q (claude|opencode|copilot|agy)", name)
}
