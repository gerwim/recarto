package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/features"
)

func TestInitTaskOnlyByScope(t *testing.T) {
	for _, scope := range []string{"repo", "user"} {
		t.Run(scope, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("RECARTO_CONFIG", filepath.Join(home, "config.toml"))
			base := root
			docs := []string{"AGENTS.md"}
			configs := []string{".mcp.json", "opencode.json", ".agents/mcp_config.json"}
			hooks := []string{".claude/settings.json", ".opencode/plugins/recarto.js", ".agents/hooks.json", ".github/hooks/recarto.json"}
			if scope == "user" {
				base = home
				docs = []string{".claude/CLAUDE.md", ".config/opencode/AGENTS.md", ".gemini/AGENTS.md", ".copilot/copilot-instructions.md"}
				configs = []string{".claude.json", ".config/opencode/opencode.json", ".gemini/config/mcp_config.json", ".copilot/mcp-config.json"}
				hooks = []string{".claude/settings.json", ".config/opencode/plugins/recarto.js", ".gemini/config/hooks.json", ".copilot/hooks/recarto.json"}
			}
			file := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
			const sentinel = "Keep my instructions.\n"
			for _, rel := range docs {
				if err := os.MkdirAll(filepath.Dir(file(rel)), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file(rel), []byte(sentinel), 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"--agent", "claude,opencode,agy,copilot", "--scope", scope}
			run := func(single bool) map[string]string {
				t.Helper()
				opts := args
				want := []any{"serve"}
				if single {
					opts = append(opts, "--task-only")
					want = append(want, "--task-only")
				}
				var out bytes.Buffer
				if err := Init(&out, root, "recarto", opts); err != nil {
					t.Fatal(err)
				}
				snapshot := map[string]string{}
				for _, rel := range append(append(docs, configs...), hooks...) {
					text, err := os.ReadFile(file(rel))
					if err != nil {
						t.Fatal(err)
					}
					snapshot[rel] = string(text)
				}
				for _, rel := range hooks {
					checkTaskOnlyHookFlags(t, rel, snapshot[rel], single)
				}
				for _, rel := range docs {
					s := snapshot[rel]
					if !strings.HasPrefix(s, sentinel) || strings.Count(s, "<!-- recarto:begin -->") != 1 || !strings.Contains(s, "get_task_context") || strings.Contains(s, "search_graph") == single || strings.Contains(s, "record_memory") == single {
						t.Errorf("%s instructions: %q", rel, s)
					}
				}
				for _, rel := range configs {
					doc, err := agents.ReadJSONObject(file(rel))
					if err != nil {
						t.Fatal(err)
					}
					if strings.HasSuffix(rel, "opencode.json") {
						got := doc["mcp"].(map[string]any)["recarto"].(map[string]any)["command"]
						if !reflect.DeepEqual(got, append([]any{"recarto"}, want...)) {
							t.Errorf("%s command: %v", rel, got)
						}
						continue
					}
					entry := doc["mcpServers"].(map[string]any)["recarto"].(map[string]any)
					if !reflect.DeepEqual(entry["args"], want) {
						t.Errorf("%s args: %v", rel, entry)
					}
					if strings.HasSuffix(rel, "mcp_config.json") {
						tools := entry["tools"].(map[string]any)
						for _, name := range []string{"get_task_context", "record_memory", "search_content", "get_code_snippet"} {
							spec, _ := tools[name].(map[string]any)
							if (spec["eager"] == true) != (!single || name == "get_task_context") {
								t.Errorf("eager tools: %v", tools)
							}
						}
					}
				}
				return snapshot
			}
			original := run(false)
			if !reflect.DeepEqual(run(true), run(true)) {
				t.Error("repeating task-only init rewrote settings or instructions")
			}
			if !reflect.DeepEqual(original, run(false)) {
				t.Error("switching back did not restore full hooks, settings and instructions")
			}
		})
	}
}

func checkTaskOnlyHookFlags(t *testing.T, path, text string, single bool) {
	t.Helper()
	agentFlags := strings.Count(text, "--agent")
	if agentFlags == 0 {
		t.Errorf("%s has no agent hooks", path)
	}
	want := 0
	if single {
		want = agentFlags
		if strings.HasSuffix(path, ".js") {
			want = 1 // All events use the same spawn call.
		}
	}
	if got := strings.Count(text, "--task-only"); got != want {
		t.Errorf("%s has %d task-only hook flags, want %d", path, got, want)
	}
}

func TestInitTaskOnlyBlockedBeforeWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("RECARTO_CONFIG", path)
	if err := features.Save(path, features.Set{features.GraphTools: false}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err := Init(io.Discard, dir, "recarto", []string{"--agent", "agy", "--task-only"})
	if err == nil || !strings.Contains(err.Error(), "graph-tools") {
		t.Errorf("disabled graph: %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Errorf("unexpected install: %v %v", files, err)
	}
}

func TestInitCoreByScopeAndMutualExclusion(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("RECARTO_CONFIG", filepath.Join(home, "config.toml"))

	if err := Init(io.Discard, root, "recarto", []string{"--agent", "agy", "--core", "--task-only"}); err == nil {
		t.Fatal("expected error when combining --core and --task-only")
	}

	args := []string{"--agent", "claude,opencode,agy,copilot", "--scope", "repo", "--core"}
	var out bytes.Buffer
	if err := Init(&out, root, "recarto", args); err != nil {
		t.Fatal(err)
	}
	docs, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(docs)
	for _, want := range []string{"get_task_context", "get_code_snippet", "search_content", "search_graph", "recall_memory", "get_memory", "record_memory", "record_bug"} {
		if !strings.Contains(s, want) {
			t.Errorf("core AGENTS.md missing %s:\n%s", want, s)
		}
	}
	for _, banned := range []string{"trace_call_path", "rate_memory", "forget_memory", "get_file_outline", "report_recarto_issue"} {
		if strings.Contains(s, banned) {
			t.Errorf("core AGENTS.md still mentions %s:\n%s", banned, s)
		}
	}
	oc, err := agents.ReadJSONObject(filepath.Join(root, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	gotCmd := oc["mcp"].(map[string]any)["recarto"].(map[string]any)["command"]
	if !reflect.DeepEqual(gotCmd, []any{"recarto", "serve", "--core"}) {
		t.Errorf("opencode command = %v", gotCmd)
	}
	plug, err := os.ReadFile(filepath.Join(root, ".opencode", "plugins", "recarto.js"))
	if err != nil || !strings.Contains(string(plug), "--core") {
		t.Errorf("opencode plugin missing --core flag: %v", err)
	}
}
