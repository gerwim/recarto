package agents

import (
	"os"
	"os/exec"
	"path/filepath"
)

// Scope selects where an agent integration is installed: per-repository (the
// project's own config files) or per-user (the agent's global config).
type Scope int

const (
	ScopeRepo Scope = iota
	ScopeUser
)

func (s Scope) String() string {
	if s == ScopeUser {
		return "user"
	}
	return "repo"
}

// Paths resolves config locations for an install. Dir is the repo root; Home is
// the user's home directory (used by ScopeUser targets).
type Paths struct {
	Scope    Scope
	Dir      string
	Home     string
	Core     bool // install the compact 8-tool core MCP server and its matching guidance
	TaskOnly bool // install the one-tool MCP server and its matching guidance
}

// ServeArgs returns the JSON command arguments shared by all clients.
func (p Paths) ServeArgs() []any {
	if p.TaskOnly {
		return []any{"serve", "--task-only"}
	}
	if p.Core {
		return []any{"serve", "--core"}
	}
	return []any{"serve"}
}

// HookFlags carries the installed profile to each hook. Another client may
// have a different catalogue open on the same repository.
func (p Paths) HookFlags(agent string) []string {
	flags := []string{"--agent", agent}
	if p.TaskOnly {
		flags = append(flags, "--task-only")
	} else if p.Core {
		flags = append(flags, "--core")
	}
	return flags
}

// RepoFile joins parts onto the repo root.
func (p Paths) RepoFile(parts ...string) string {
	return filepath.Join(append([]string{p.Dir}, parts...)...)
}

// UserFile joins parts onto the user home.
func (p Paths) UserFile(parts ...string) string {
	return filepath.Join(append([]string{p.Home}, parts...)...)
}

// InstallResult summarizes one agent's install for human-readable CLI output.
type InstallResult struct {
	Agent string
	MCP   string // "configured" | "already present"
	Hooks string // "written" | "plugin written" | "installed N" | ...
	Docs  string // "written"
}

// Supported is the ordered set of agent names recarto can integrate with, each
// paired with the executables it looks for on PATH during auto-detection.
var Supported = []struct {
	Name string
	Exes []string
}{
	{"claude", []string{"claude"}},
	{"opencode", []string{"opencode", "opencode2"}}, // OpenCode 2 also installs an opencode2 alias
	{"copilot", []string{"copilot"}},
	{"agy", []string{"agy"}},
}

// Detect returns the supported agent names whose CLI is found on PATH.
func Detect() []string {
	var found []string
	for _, s := range Supported {
		for _, exe := range s.Exes {
			if _, err := exec.LookPath(exe); err == nil {
				found = append(found, s.Name)
				break
			}
		}
	}
	return found
}

// HomeDir returns the current user's home directory.
func HomeDir() (string, error) { return os.UserHomeDir() }
