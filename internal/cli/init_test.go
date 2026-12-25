package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitClaudeRepoScope(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := Init(&out, dir, "recarto", []string{"--agent", "claude", "--scope", "repo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mcp.json")); err != nil {
		t.Errorf(".mcp.json not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.json")); err != nil {
		t.Errorf("settings.json not created: %v", err)
	}
	if !strings.Contains(out.String(), "claude") || !strings.Contains(out.String(), "mcp:") {
		t.Errorf("init output missing summary:\n%s", out.String())
	}
}

func TestInitAllAgentsRepoScope(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	err := Init(&out, dir, "/bin/recarto", []string{"--agent", "claude,opencode,copilot,agy", "--scope", "repo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		".mcp.json", "opencode.json", filepath.Join(".github", "hooks", "recarto.json"),
		"AGENTS.md", filepath.Join(".opencode", "plugins", "recarto.js"),
		filepath.Join(".agents", "mcp_config.json"), filepath.Join(".agents", "hooks.json"),
	} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	for _, want := range []string{"claude", "opencode", "copilot", "agy"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output should summarize %q:\n%s", want, out.String())
		}
	}
}

func TestInitAgyUserScopeAndAliasNormalization(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	var out bytes.Buffer
	err := Init(&out, dir, "/bin/recarto", []string{"--agent", "agy,antigravity", "--scope", "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "agents=agy)") {
		t.Errorf("expected normalized & deduped agents=agy in header:\n%s", out.String())
	}
	if strings.Count(out.String(), "  agy ") != 1 {
		t.Errorf("expected exactly 1 agy summary line:\n%s", out.String())
	}
	for _, rel := range []string{
		filepath.Join(".gemini", "config", "mcp_config.json"),
		filepath.Join(".gemini", "config", "hooks.json"),
		filepath.Join(".gemini", "AGENTS.md"),
	} {
		if _, err := os.Stat(filepath.Join(home, rel)); err != nil {
			t.Errorf("missing user-scope %s: %v", rel, err)
		}
	}
}

func TestInitUnknownAgentErrors(t *testing.T) {
	if err := Init(&bytes.Buffer{}, t.TempDir(), "/bin/recarto", []string{"--agent", "vim", "--scope", "repo"}); err == nil {
		t.Error("expected error for unknown agent")
	}
}

func TestInitInvalidScopeErrors(t *testing.T) {
	if err := Init(&bytes.Buffer{}, t.TempDir(), "/bin/recarto", []string{"--scope", "galaxy"}); err == nil {
		t.Error("expected error for invalid scope")
	}
}

func TestInitPrintsTheClaudeCodeNote(t *testing.T) {
	old := claudeCodeNote
	t.Cleanup(func() { claudeCodeNote = old })
	run := func(note, agent string) []string {
		t.Helper()
		claudeCodeNote = func() string { return note }
		var out bytes.Buffer
		if err := Init(&out, t.TempDir(), "recarto", []string{"--agent", agent, "--scope", "repo"}); err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	}
	if lines := run("warning: X", "claude"); len(lines) != 3 || !strings.HasPrefix(lines[1], "  claude") || lines[2] != "  warning: X" {
		t.Errorf("claude init output = %q, want the note right after the claude line", lines)
	}
	if lines := run("warning: X", "agy"); len(lines) != 2 {
		t.Errorf("agy init output = %q, want no note", lines)
	}
	if lines := run("warning: X", "opencode"); len(lines) != 3 || strings.Contains(lines[2], "warning: X") || !strings.Contains(lines[2], "--core") {
		t.Errorf("opencode init output = %q, want --core tip and no claude warning", lines)
	}
	if lines := run("", "claude"); len(lines) != 2 {
		t.Errorf("init output with no note = %q, want the header and the agent line", lines)
	}
}

func TestInitRecommendsCoreForEagerSchemaHosts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("RECARTO_CONFIG", filepath.Join(home, "config.toml"))

	for _, tc := range []struct {
		args    []string
		wantTip int
	}{
		{[]string{"--agent", "opencode", "--scope", "repo"}, 1},
		{[]string{"--agent", "copilot", "--scope", "repo"}, 1},
		{[]string{"--agent", "opencode,copilot", "--scope", "repo"}, 1},
		{[]string{"--agent", "opencode", "--scope", "repo", "--core"}, 0},
		{[]string{"--agent", "opencode", "--scope", "repo", "--task-only"}, 0},
		{[]string{"--agent", "claude,agy", "--scope", "repo"}, 0},
	} {
		var out bytes.Buffer
		if err := Init(&out, t.TempDir(), "recarto", tc.args); err != nil {
			t.Fatalf("Init(%v): %v", tc.args, err)
		}
		if got := strings.Count(out.String(), "tip: pass --core"); got != tc.wantTip {
			t.Errorf("Init(%v) --core tip count = %d, want %d:\n%s", tc.args, got, tc.wantTip, out.String())
		}
	}
}
