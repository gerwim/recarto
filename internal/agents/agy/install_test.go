package agy

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/agents"
)

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return m
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRepoScopeAndIdempotency(t *testing.T) {
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	dir := t.TempDir()
	p := agents.Paths{Scope: agents.ScopeRepo, Dir: dir, Home: t.TempDir()}

	res, err := Install(p, "/usr/local/bin/recarto")
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != "agy" || res.MCP != "configured" || res.Hooks != "installed 6" || res.Docs != "written" {
		t.Fatalf("unexpected result: %+v", res)
	}

	mcp := readJSON(t, filepath.Join(dir, ".agents", "mcp_config.json"))
	servers := mcp["mcpServers"].(map[string]any)
	rec := servers["recarto"].(map[string]any)
	if rec["command"] != "/usr/local/bin/recarto" {
		t.Fatalf("command = %v", rec["command"])
	}
	tools := rec["tools"].(map[string]any)
	wantEager := []string{"recall_memory", "record_memory", "record_bug", "get_task_context", "search_graph", "search_content", "get_code_snippet"}
	if len(tools) != len(wantEager) {
		t.Fatalf("tools len = %d, want %d: %v", len(tools), len(wantEager), tools)
	}
	if tools["rate_memory"] != nil {
		t.Errorf("rate_memory should stay lazy (absent from eager tools)")
	}
	for _, name := range wantEager {
		entry := tools[name].(map[string]any)
		if entry["eager"] != true {
			t.Errorf("%s eager = %v, want true", name, entry["eager"])
		}
	}

	hooks := readJSON(t, filepath.Join(dir, ".agents", "hooks.json"))
	if _, ok := hooks["recarto"].(map[string]any); !ok {
		t.Fatalf("missing recarto key in hooks.json: %v", hooks)
	}
	docs, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if err != nil || !strings.Contains(string(docs), "<!-- recarto:begin -->") {
		t.Fatalf("AGENTS.md missing managed block: %v", err)
	}

	// Re-run is idempotent.
	res2, err := Install(p, "/usr/local/bin/recarto")
	if err != nil {
		t.Fatal(err)
	}
	if res2.MCP != "already present" || res2.Hooks != "already present" {
		t.Fatalf("second run not idempotent: %+v", res2)
	}

	// Binary drift upgrades both configs in place.
	res3, err := Install(p, "/opt/recarto/bin/recarto")
	if err != nil {
		t.Fatal(err)
	}
	if res3.MCP != "configured" || res3.Hooks != "installed 6" {
		t.Fatalf("binary drift should update: %+v", res3)
	}
	mcp3 := readJSON(t, filepath.Join(dir, ".agents", "mcp_config.json"))
	if mcp3["mcpServers"].(map[string]any)["recarto"].(map[string]any)["command"] != "/opt/recarto/bin/recarto" {
		t.Fatalf("command not updated after drift")
	}
}

func TestInstallUserScopeLeavesGEMINIAlone(t *testing.T) {
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	home := t.TempDir()
	geminiMD := filepath.Join(home, ".gemini", "GEMINI.md")
	if err := os.MkdirAll(filepath.Dir(geminiMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(geminiMD, []byte("# Custom GEMINI.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := agents.Paths{Scope: agents.ScopeUser, Dir: t.TempDir(), Home: home}
	res, err := Install(p, "/usr/local/bin/recarto")
	if err != nil {
		t.Fatal(err)
	}
	if res.MCP != "configured" || res.Hooks != "installed 6" || res.Docs != "written" {
		t.Fatalf("unexpected user scope result: %+v", res)
	}

	for _, rel := range []string{
		filepath.Join(".gemini", "config", "mcp_config.json"),
		filepath.Join(".gemini", "config", "hooks.json"),
		filepath.Join(".gemini", "AGENTS.md"),
	} {
		if _, err := os.Stat(filepath.Join(home, rel)); err != nil {
			t.Errorf("expected %s to exist: %v", rel, err)
		}
	}

	gotGemini, err := os.ReadFile(geminiMD)
	if err != nil || string(gotGemini) != "# Custom GEMINI.md\n" {
		t.Fatalf("GEMINI.md was modified: %q, err=%v", string(gotGemini), err)
	}
}

func TestInstallPreservesUserConfigAndTogglesEagerTools(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("RECARTO_CONFIG", cfgPath)
	dir := t.TempDir()
	p := agents.Paths{Scope: agents.ScopeRepo, Dir: dir, Home: t.TempDir()}

	mcpPath := filepath.Join(dir, ".agents", "mcp_config.json")
	writeJSON(t, mcpPath, map[string]any{
		"mcpServers": map[string]any{
			"other": map[string]any{"command": "other-mcp"},
			"recarto": map[string]any{
				"command":        "/old/recarto",
				"args":           []any{"serve"},
				"env":            map[string]any{"FOO": "bar"},
				"timeoutSeconds": 30,
				"tools": map[string]any{
					"custom_tool":   map[string]any{"eager": true},
					"recall_memory": map[string]any{"background": true},
				},
			},
		},
	})
	hooksPath := filepath.Join(dir, ".agents", "hooks.json")
	writeJSON(t, hooksPath, map[string]any{
		"customHook": map[string]any{"SessionStart": []any{}},
		"recarto": map[string]any{
			"enabled": false,
		},
	})

	if _, err := Install(p, "/new/recarto"); err != nil {
		t.Fatal(err)
	}

	mcp := readJSON(t, mcpPath)
	servers := mcp["mcpServers"].(map[string]any)
	if servers["other"].(map[string]any)["command"] != "other-mcp" {
		t.Fatalf("unrelated server lost")
	}
	rec := servers["recarto"].(map[string]any)
	if rec["timeoutSeconds"] != float64(30) || rec["env"].(map[string]any)["FOO"] != "bar" {
		t.Fatalf("user keys on mcpServers.recarto lost: %v", rec)
	}
	tools := rec["tools"].(map[string]any)
	if tools["custom_tool"].(map[string]any)["eager"] != true {
		t.Fatalf("custom_tool lost")
	}
	if tools["recall_memory"].(map[string]any)["background"] != true || tools["recall_memory"].(map[string]any)["eager"] != true {
		t.Fatalf("recall_memory lost background or missing eager: %v", tools["recall_memory"])
	}

	hooks := readJSON(t, hooksPath)
	if _, ok := hooks["customHook"]; !ok {
		t.Fatalf("unrelated hook lost")
	}
	if hooks["recarto"].(map[string]any)["enabled"] != false {
		t.Fatalf("recarto.enabled lost")
	}

	// Disable memory-tools -> removes memory eager entries, keeps background on recall_memory and graph eager entries.
	if err := os.WriteFile(cfgPath, []byte("memory-tools = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Install(p, "/new/recarto")
	if err != nil {
		t.Fatal(err)
	}
	if res.MCP != "configured" {
		t.Fatalf("toggling memory-tools should update MCP: %+v", res)
	}
	tools = readJSON(t, mcpPath)["mcpServers"].(map[string]any)["recarto"].(map[string]any)["tools"].(map[string]any)
	if _, ok := tools["record_memory"]; ok {
		t.Errorf("record_memory should be removed when memory-tools=false")
	}
	if _, ok := tools["recall_memory"].(map[string]any)["eager"]; ok {
		t.Errorf("recall_memory.eager should be removed when memory-tools=false")
	}
	if tools["recall_memory"].(map[string]any)["background"] != true {
		t.Errorf("recall_memory.background should be preserved")
	}
	if tools["search_graph"].(map[string]any)["eager"] != true {
		t.Errorf("search_graph should remain eager")
	}

	// Disable both memory-tools and graph-tools on a clean install -> tools key omitted.
	dir2 := t.TempDir()
	if err := os.WriteFile(cfgPath, []byte("memory-tools = false\ngraph-tools = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(agents.Paths{Scope: agents.ScopeRepo, Dir: dir2, Home: t.TempDir()}, "/new/recarto"); err != nil {
		t.Fatal(err)
	}
	if rec2 := readJSON(t, filepath.Join(dir2, ".agents", "mcp_config.json"))["mcpServers"].(map[string]any)["recarto"].(map[string]any); rec2["tools"] != nil {
		t.Errorf("empty tools map should be omitted when both features are off: %v", rec2)
	}
}

func TestInstallCoreTogglesGetMemoryEagerAndRestoresDefault(t *testing.T) {
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	dir, home := t.TempDir(), t.TempDir()
	mcpPath := filepath.Join(dir, ".agents", "mcp_config.json")

	if _, err := Install(agents.Paths{Scope: agents.ScopeRepo, Dir: dir, Home: home, Core: true}, "/bin/recarto"); err != nil {
		t.Fatal(err)
	}
	tools := readJSON(t, mcpPath)["mcpServers"].(map[string]any)["recarto"].(map[string]any)["tools"].(map[string]any)
	if len(tools) != 8 || tools["get_memory"] == nil || tools["get_memory"].(map[string]any)["eager"] != true {
		t.Fatalf("core install should mark all 8 core tools eager, got %d: %v", len(tools), tools)
	}

	// Switching back to full default removes get_memory from eager tools.
	if _, err := Install(agents.Paths{Scope: agents.ScopeRepo, Dir: dir, Home: home}, "/bin/recarto"); err != nil {
		t.Fatal(err)
	}
	tools = readJSON(t, mcpPath)["mcpServers"].(map[string]any)["recarto"].(map[string]any)["tools"].(map[string]any)
	if len(tools) != 7 || tools["get_memory"] != nil {
		t.Fatalf("restoring default should leave 7 eager tools without get_memory, got %d: %v", len(tools), tools)
	}
}

func TestHookCommandQuotingWithSpaces(t *testing.T) {
	prev := goos
	t.Cleanup(func() { goos = prev })

	goos = "linux"
	unixCmd := hookCommand("/opt/my tools/recarto's/recarto", "session-start", agents.Paths{})
	if !strings.HasPrefix(unixCmd, "'/opt/my tools/recarto'\\''s/recarto' hook session-start --agent agy") {
		t.Fatalf("unexpected unix cmd: %s", unixCmd)
	}
	if runtime.GOOS != "windows" {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "my tools")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(binDir, "recarto")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmdStr := hookCommand(bin, "post-read", agents.Paths{})
		out, err := exec.Command("sh", "-c", cmdStr).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "hook post-read --agent agy" {
			t.Fatalf("sh -c failed: err=%v out=%q", err, string(out))
		}
	}

	goos = "windows"
	winCmd := hookCommand(`C:\Program Files (x86)\Recarto\recarto.exe`, "pre-invocation", agents.Paths{})
	want := `call "C:\Program Files (x86)\Recarto\recarto.exe" hook pre-invocation --agent agy`
	if winCmd != want {
		t.Fatalf("windows cmd = %q, want %q", winCmd, want)
	}
}
