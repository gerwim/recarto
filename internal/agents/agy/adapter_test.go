package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/memory"
)

func initTestRepo(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"add", "."},
		{"commit", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
}

func neutralizeEnv(t *testing.T) string {
	t.Helper()
	for _, k := range []string{
		"RECARTO_WORKSPACE", "RECARTO_REPOS",
		"RECARTO_SYNC_URL", "RECARTO_SYNC_KEY", "RECARTO_SYNC_REPO",
		"RECARTO_SYNC_INTERVAL", "RECARTO_SYNC_TIMEOUT",
		"RECARTO_LARGE_READ_TOKENS",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	cacheDir := t.TempDir()
	t.Setenv("RECARTO_CACHE_DIR", cacheDir)
	return cacheDir
}

func openRepoApp(t *testing.T, repo string, clk clock.Clock) *app.App {
	t.Helper()
	if clk == nil {
		clk = clock.NewFake(time.UnixMilli(1_700_000_000_000))
	}
	a, err := app.Open(app.Config{CWD: repo, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	release, err := app.MarkServing(a.Git.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return a
}

func decodeInjectedMessage(t *testing.T, raw string) string {
	t.Helper()
	var doc struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("unmarshal injectSteps %q: %v", raw, err)
	}
	if len(doc.InjectSteps) == 0 {
		return ""
	}
	return doc.InjectSteps[0].SystemMessage.SystemMessage
}

func TestSessionStartAndStalePendingPruning(t *testing.T) {
	cacheDir := neutralizeEnv(t)
	repo := t.TempDir()
	initTestRepo(t, repo, map[string]string{"main.go": "package main\n\nfunc main() {}\n"})

	fakeClk := clock.NewFake(time.Unix(1_700_000_000, 0))
	a := openRepoApp(t, repo, fakeClk)
	ctx := context.Background()

	// Seed a stale and a fresh pending directory before SessionStart.
	pendingBase := filepath.Join(cacheDir, "agy-pending")
	staleDir := filepath.Join(pendingBase, "stale-conv")
	freshDir := filepath.Join(pendingBase, "fresh-conv")
	for _, d := range []string{staleDir, freshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staleFile := filepath.Join(staleDir, "0000000001-aa.json")
	freshFile := filepath.Join(freshDir, "0000000001-bb.json")
	if err := os.WriteFile(staleFile, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshFile, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	staleTime := fakeClk.Now().Add(-25 * time.Hour)
	freshTime := fakeClk.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(staleFile, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshFile, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}

	// Empty SessionStart result emits {} and prunes stale pending entries.
	ad := &Adapter{Clock: fakeClk}
	var emptyOut bytes.Buffer
	if err := ad.Encode(agents.KindSessionStart, &emptyOut, agents.Result{}); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(emptyOut.String()) != "{}" {
		t.Fatalf("empty SessionStart = %q, want {}", emptyOut.String())
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("stale pending dir should be pruned, err=%v", err)
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Errorf("fresh pending file should survive: %v", err)
	}

	// Non-empty session start injects via injectSteps (never hookSpecificOutput) and stamps agent="agy".
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:  memory.KindDecision,
		Title: "use agy adapter",
		Body:  "agy uses injectSteps",
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := agents.RunHook(ctx, agents.Opened(a), &Adapter{Clock: fakeClk}, agents.KindSessionStart,
		strings.NewReader(`{"conversationId":"conv-1","workspacePaths":["`+repo+`"]}`), &out); err != nil {
		t.Fatal(err)
	}
	raw := out.String()
	if strings.Contains(raw, "hookSpecificOutput") {
		t.Fatalf("SessionStart must not emit hookSpecificOutput: %s", raw)
	}
	msg := decodeInjectedMessage(t, raw)
	if !strings.Contains(msg, "use agy adapter") {
		t.Fatalf("SessionStart missing seeded memory: %s", msg)
	}

	var agentName string
	if err := a.Store.DB.QueryRow(`SELECT agent FROM sessions WHERE id = 'conv-1'`).Scan(&agentName); err != nil {
		t.Fatal(err)
	}
	if agentName != "agy" {
		t.Fatalf("sessions.agent = %q, want agy", agentName)
	}
}

func TestReadFileDeferredVersionStampAndTranscript(t *testing.T) {
	neutralizeEnv(t)
	repo := t.TempDir()

	// Build a file > 16 KB (large-read threshold) with indexed symbols for version A (500 lines),
	// then modify it to version B (510 lines) between EnqueueRead and PreInvocation.
	var sbA strings.Builder
	var transcriptA strings.Builder
	transcriptA.WriteString("Showing lines 1-500 of 500\n")
	sbA.WriteString("package main\nfunc Big() {}\n")
	transcriptA.WriteString("1: package main\n2: func Big() {}\n")
	for i := 3; i <= 500; i++ {
		line := fmt.Sprintf("// line %03d: %s\n", i, strings.Repeat("a", 35))
		sbA.WriteString(line)
		fmt.Fprintf(&transcriptA, "%d: %s", i, line)
	}
	target := filepath.Join(repo, "big.go")
	initTestRepo(t, repo, map[string]string{"big.go": sbA.String()})
	infoA, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	a := openRepoApp(t, repo, nil)
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, repo, graph.NewSource(repo)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:  memory.KindBug,
		Title: "big file bug",
		Body:  "watch out",
		Refs:  []memory.Ref{{Type: memory.RefFile, Value: "big.go"}},
	}); err != nil {
		t.Fatal(err)
	}

	transcriptDir := t.TempDir()
	fullTranscript := filepath.Join(transcriptDir, "transcript_full.jsonl")
	shortTranscript := filepath.Join(transcriptDir, "transcript.jsonl")
	if err := os.WriteFile(shortTranscript, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	line1, _ := json.Marshal(map[string]any{"step_index": 1, "content": transcriptA.String()})
	if err := os.WriteFile(fullTranscript, append(line1, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	ad := &Adapter{}
	var postReadOut bytes.Buffer
	err = ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{
		"conversationId":"conv-read",
		"cwd":%q,
		"transcriptPath":%q,
		"stepIdx":1,
		"toolCall":{"id":"t1","name":"read_file","args":{"Path":"big.go","StartLine":1,"EndLine":500}}
	}`, repo, shortTranscript)), &postReadOut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(postReadOut.String()) != "{}" {
		t.Fatalf("PostToolUse must emit {}: %q", postReadOut.String())
	}

	// Modify file on disk to version B (510 lines, larger size, newer mtime) BEFORE PreInvocation drains.
	var sbB strings.Builder
	var transcriptB strings.Builder
	transcriptB.WriteString("Showing lines 1-500 of 510\n")
	for i := 1; i <= 510; i++ {
		line := fmt.Sprintf("// line %03d: %s\n", i, strings.Repeat("b", 35))
		sbB.WriteString(line)
		if i <= 500 {
			fmt.Fprintf(&transcriptB, "%d: %s", i, line)
		}
	}
	if err := os.WriteFile(target, []byte(sbB.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	mtimeB := infoA.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(target, mtimeB, mtimeB); err != nil {
		t.Fatal(err)
	}

	var preOut1 bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-read","cwd":"`+repo+`"}`), &preOut1); err != nil {
		t.Fatal(err)
	}
	msg1 := decodeInjectedMessage(t, preOut1.String())
	if !strings.Contains(msg1, "big file bug") {
		t.Errorf("expected anchored bug in PreInvocation: %s", msg1)
	}
	if !strings.Contains(msg1, "big.go is large") || !strings.Contains(msg1, "get_file_outline") {
		t.Errorf("expected large-read nudge using version A's Showing lines total (500), got: %s", msg1)
	}

	// First read of version B (lines 1-500) must NOT be flagged as a repeat read because A was recorded under A's stamp.
	line2, _ := json.Marshal(map[string]any{"step_index": 2, "content": transcriptB.String()})
	if err := os.WriteFile(fullTranscript, append(line2, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{
		"conversationId":"conv-read",
		"cwd":%q,
		"transcriptPath":%q,
		"stepIdx":2,
		"toolCall":{"id":"t2","name":"read_file","args":{"Path":"big.go","StartLine":1,"EndLine":500}}
	}`, repo, shortTranscript)), io.Discard); err != nil {
		t.Fatal(err)
	}
	var preOut2 bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-read","cwd":"`+repo+`"}`), &preOut2); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(preOut2.String(), "already have") || strings.Contains(preOut2.String(), "not changed") {
		t.Fatalf("first read of modified version B falsely flagged as repeat read: %s", preOut2.String())
	}
	if strings.TrimSpace(preOut2.String()) != "{}" {
		t.Fatalf("first read of modified version B expected {}, got: %s", preOut2.String())
	}

	// Second read of version B (same range 1-500) MUST be flagged as a partial repeat read.
	line3, _ := json.Marshal(map[string]any{"step_index": 3, "content": transcriptB.String()})
	if err := os.WriteFile(fullTranscript, append(line3, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{
		"conversationId":"conv-read",
		"cwd":%q,
		"transcriptPath":%q,
		"stepIdx":3,
		"toolCall":{"id":"t3","name":"read_file","args":{"Path":"big.go","StartLine":1,"EndLine":500}}
	}`, repo, shortTranscript)), io.Discard); err != nil {
		t.Fatal(err)
	}
	var preOut3 bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-read","cwd":"`+repo+`"}`), &preOut3); err != nil {
		t.Fatal(err)
	}
	msg3 := decodeInjectedMessage(t, preOut3.String())
	if !strings.Contains(msg3, "already have lines 1-500 of big.go") || !strings.Contains(msg3, "have not changed") {
		t.Fatalf("second read of version B should be flagged as partial repeat read: %s", msg3)
	}
	if strings.Contains(msg3, "already have all of") {
		t.Fatalf("partial read 1-500 of 510 misclassified as whole-file repeat: %s", msg3)
	}
}

func TestReadFilePartialNotMisclassifiedAfterShrinkAndMissingTranscript(t *testing.T) {
	neutralizeEnv(t)
	repo := t.TempDir()

	// Version A has 100 lines (>16KB) with indexed symbols and we read only lines 1-50.
	var sbA, trA, trANoHdr strings.Builder
	trA.WriteString("Showing lines 1-50 of 100\n")
	headerLines := []string{"package main\n", "func Shrink() {}\n"}
	for i, line := range headerLines {
		sbA.WriteString(line)
		fmt.Fprintf(&trA, "%d: %s", i+1, line)
		fmt.Fprintf(&trANoHdr, "%d: %s", i+1, line)
	}
	for i := 3; i <= 100; i++ {
		line := fmt.Sprintf("// %03d %s\n", i, strings.Repeat("z", 340))
		sbA.WriteString(line)
		if i <= 50 {
			fmt.Fprintf(&trA, "%d: %s", i, line)
			fmt.Fprintf(&trANoHdr, "%d: %s", i, line)
		}
	}
	target := filepath.Join(repo, "shrink.go")
	initTestRepo(t, repo, map[string]string{"shrink.go": sbA.String()})
	infoA, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	a := openRepoApp(t, repo, nil)
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, repo, graph.NewSource(repo)); err != nil {
		t.Fatal(err)
	}
	syms, err := a.Graph.Outline(ctx, repo, "shrink.go")
	if err != nil || len(syms) == 0 {
		t.Fatalf("expected indexed symbols in shrink.go, got syms=%d err=%v", len(syms), err)
	}

	trPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	l1, _ := json.Marshal(map[string]any{"step_index": 1, "content": trA.String()})
	l2, _ := json.Marshal(map[string]any{"step_index": 2, "content": trANoHdr.String()})
	if err := os.WriteFile(trPath, append(append(l1, '\n'), append(l2, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}

	ad := &Adapter{}
	if err := ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{
		"conversationId":"conv-shrink",
		"cwd":%q,
		"transcriptPath":%q,
		"stepIdx":1,
		"toolCall":{"id":"t1","name":"read_file","args":{"Path":"shrink.go","StartLine":1,"EndLine":50}}
	}`, repo, trPath)), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{
		"conversationId":"conv-shrink-nohdr",
		"cwd":%q,
		"transcriptPath":%q,
		"stepIdx":2,
		"toolCall":{"id":"t2","name":"read_file","args":{"Path":"shrink.go","StartLine":1,"EndLine":50}}
	}`, repo, trPath)), io.Discard); err != nil {
		t.Fatal(err)
	}

	// Shrink file to 40 lines before PreInvocation.
	var sbB strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&sbB, "// %03d short\n", i)
	}
	if err := os.WriteFile(target, []byte(sbB.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	mtimeB := infoA.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(target, mtimeB, mtimeB); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-shrink","cwd":"`+repo+`"}`), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "is large") || strings.Contains(out.String(), "get_file_outline") {
		t.Fatalf("partial read 1-50 of 100 misclassified as whole file after shrink: %s", out.String())
	}
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected {} for conv-shrink, got: %s", out.String())
	}

	var outNoHdr bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-shrink-nohdr","cwd":"`+repo+`"}`), &outNoHdr); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(outNoHdr.String(), "is large") || strings.Contains(outNoHdr.String(), "get_file_outline") {
		t.Fatalf("partial read without Showing lines header misclassified as whole file after shrink: %s", outNoHdr.String())
	}
	if strings.TrimSpace(outNoHdr.String()) != "{}" {
		t.Fatalf("expected {} for conv-shrink-nohdr, got: %s", outNoHdr.String())
	}

	testMissingTranscriptDegradesCleanly(t, ctx, ad, a, repo)
}

func testMissingTranscriptDegradesCleanly(t *testing.T, ctx context.Context, ad *Adapter, a *app.App, repo string) {
	t.Helper()
	// Missing transcript degrades cleanly: anchored note surfaces, no false repeat-read or large-read nudge.
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:  memory.KindDoNotRepeat,
		Title: "anchored note",
		Body:  "do not do X",
		Refs:  []memory.Ref{{Type: memory.RefFile, Value: "shrink.go"}},
	}); err != nil {
		t.Fatal(err)
	}
	missingTr := filepath.Join(t.TempDir(), "missing.jsonl")
	if err := ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{
		"conversationId":"conv-notr",
		"cwd":%q,
		"transcriptPath":%q,
		"stepIdx":3,
		"toolCall":{"id":"t3","name":"read_file","args":{"Path":"shrink.go"}}
	}`, repo, missingTr)), io.Discard); err != nil {
		t.Fatal(err)
	}
	var out2 bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-notr","cwd":"`+repo+`"}`), &out2); err != nil {
		t.Fatal(err)
	}
	msg2 := decodeInjectedMessage(t, out2.String())
	if !strings.Contains(msg2, "anchored note") {
		t.Fatalf("expected anchored note without transcript: %s", msg2)
	}
	if strings.Contains(msg2, "already have") || strings.Contains(msg2, "not changed") ||
		strings.Contains(msg2, "is large") || strings.Contains(msg2, "get_file_outline") {
		t.Fatalf("unexpected repeat/large nudge without transcript: %s", msg2)
	}

	if err := ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{
		"conversationId":"conv-notr",
		"cwd":%q,
		"transcriptPath":%q,
		"stepIdx":4,
		"toolCall":{"id":"t4","name":"read_file","args":{"Path":"shrink.go"}}
	}`, repo, missingTr)), io.Discard); err != nil {
		t.Fatal(err)
	}
	var out3 bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-notr","cwd":"`+repo+`"}`), &out3); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out3.String()) != "{}" {
		t.Fatalf("second read without transcript expected {}, got: %s", out3.String())
	}
}

func TestEditWriteRunCommandAndFailedCalls(t *testing.T) {
	neutralizeEnv(t)
	repo := t.TempDir()
	initTestRepo(t, repo, map[string]string{
		"app.go": "package main\n\nfunc TargetFunc() {}\n",
	})
	a := openRepoApp(t, repo, nil)
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, repo, graph.NewSource(repo)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:  memory.KindBug,
		Title: "TargetFunc bug",
		Body:  "watch TargetFunc",
		Refs:  []memory.Ref{{Type: memory.RefFile, Value: "app.go"}, {Type: memory.RefSymbol, Value: "TargetFunc"}},
	}); err != nil {
		t.Fatal(err)
	}

	ad := &Adapter{}

	// Failed PostToolUse calls (error != "") are ignored across all tools.
	for _, tc := range []struct {
		kind agents.EventKind
		body string
	}{
		{agents.KindPostEdit, fmt.Sprintf(`{"conversationId":"conv-err","cwd":%q,"stepIdx":1,"error":"permission denied","toolCall":{"name":"edit_file","args":{"Path":"app.go"}}}`, repo)},
		{agents.KindShell, fmt.Sprintf(`{"conversationId":"conv-err","cwd":%q,"stepIdx":2,"error":"timeout","toolCall":{"name":"run_command","args":{"CommandLine":"rg TargetFunc"}}}`, repo)},
	} {
		var out bytes.Buffer
		if err := agents.RunHook(ctx, agents.Opened(a), ad, tc.kind, strings.NewReader(tc.body), &out); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(out.String()) != "{}" {
			t.Fatalf("failed PostToolUse stdout = %q, want {}", out.String())
		}
	}
	if err := ad.EnqueueRead(strings.NewReader(fmt.Sprintf(`{"conversationId":"conv-err","cwd":%q,"stepIdx":3,"error":"not found","toolCall":{"name":"read_file","args":{"Path":"app.go"}}}`, repo)), io.Discard); err != nil {
		t.Fatal(err)
	}
	var errPre bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-err"}`), &errPre); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(errPre.String()) != "{}" {
		t.Fatalf("failed calls should leave nothing pending, got %s", errPre.String())
	}

	// edit_file updates index, increments edit count, and queues anchored note for PreInvocation.
	var editOut bytes.Buffer
	if err := agents.RunHook(ctx, agents.Opened(a), ad, agents.KindPostEdit, strings.NewReader(fmt.Sprintf(
		`{"conversationId":"conv-work","cwd":%q,"stepIdx":1,"toolCall":{"name":"edit_file","args":{"Path":"app.go"}}}`, repo)), &editOut); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(editOut.String()) != "{}" {
		t.Fatalf("post-edit stdout = %q, want {}", editOut.String())
	}

	// run_command search (even zero-match grep with error=="") surfaces symbol + bug + nudge.
	var shellOut bytes.Buffer
	if err := agents.RunHook(ctx, agents.Opened(a), ad, agents.KindShell, strings.NewReader(fmt.Sprintf(
		`{"conversationId":"conv-work","cwd":%q,"stepIdx":2,"error":"","toolCall":{"name":"run_command","args":{"CommandLine":"rg TargetFunc ."}}}`, repo)), &shellOut); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(shellOut.String()) != "{}" {
		t.Fatalf("shell stdout = %q, want {}", shellOut.String())
	}

	var preOut bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-work","cwd":"`+repo+`"}`), &preOut); err != nil {
		t.Fatal(err)
	}
	msg := decodeInjectedMessage(t, preOut.String())
	if !strings.Contains(msg, "TargetFunc") || !strings.Contains(msg, "TargetFunc bug") || !strings.Contains(msg, "search_content") {
		t.Fatalf("PreInvocation missing edit/shell hints: %s", msg)
	}

	// Second PreInvocation is empty (at-most-once delivery).
	var preOut2 bytes.Buffer
	if err := ad.PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-work","cwd":"`+repo+`"}`), &preOut2); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(preOut2.String()) != "{}" {
		t.Fatalf("second PreInvocation = %q, want {}", preOut2.String())
	}
}

func TestParallelToolCallsAtomicDedupAndSubagentIsolation(t *testing.T) {
	neutralizeEnv(t)
	repo := t.TempDir()
	initTestRepo(t, repo, map[string]string{
		"a.go": "package main\n\nfunc FuncA() {}\nfunc FuncB() {}\n",
	})
	a := openRepoApp(t, repo, nil)
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, repo, graph.NewSource(repo)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:  memory.KindBug,
		Title: "shared bug",
		Body:  "hits both FuncA and FuncB",
		Refs: []memory.Ref{
			{Type: memory.RefFile, Value: "a.go"},
			{Type: memory.RefSymbol, Value: "FuncA"},
			{Type: memory.RefSymbol, Value: "FuncB"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Parallel overlapping run_command searches in one conversation.
	const n = 4
	gate := make(chan struct{})
	var wg sync.WaitGroup
	cmds := []string{"rg FuncA", "rg FuncA", "rg FuncA; rg FuncB", "rg FuncB"}
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-gate
			ad := &Adapter{}
			payload := fmt.Sprintf(`{"conversationId":"conv-par","cwd":%q,"stepIdx":%d,"toolCall":{"name":"run_command","args":{"CommandLine":%q}}}`, repo, idx+1, cmds[idx])
			_ = agents.RunHook(ctx, agents.Opened(a), ad, agents.KindShell, strings.NewReader(payload), io.Discard)
		}(i)
	}
	close(gate)
	wg.Wait()

	var preOut bytes.Buffer
	if err := (&Adapter{}).PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"conv-par","cwd":"`+repo+`"}`), &preOut); err != nil {
		t.Fatal(err)
	}
	msg := decodeInjectedMessage(t, preOut.String())
	if got := strings.Count(msg, "shared bug"); got != 1 {
		t.Errorf("shared bug delivered %d times, want 1:\n%s", got, msg)
	}
	if got := strings.Count(msg, "search_content"); got != 1 {
		t.Errorf("shell_search_nudged delivered %d times, want 1:\n%s", got, msg)
	}
	if !strings.Contains(msg, "FuncA") || !strings.Contains(msg, "FuncB") {
		t.Errorf("expected both FuncA and FuncB hints:\n%s", msg)
	}

	// Subagent conversationId gets its own isolated hint/dedup state.
	var subShell bytes.Buffer
	if err := agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindShell, strings.NewReader(fmt.Sprintf(
		`{"conversationId":"subagent-1","cwd":%q,"stepIdx":1,"toolCall":{"name":"run_command","args":{"CommandLine":"rg FuncA"}}}`, repo)), &subShell); err != nil {
		t.Fatal(err)
	}
	var subPre bytes.Buffer
	if err := (&Adapter{}).PreInvocation(ctx, agents.Opened(a), strings.NewReader(`{"conversationId":"subagent-1","cwd":"`+repo+`"}`), &subPre); err != nil {
		t.Fatal(err)
	}
	subMsg := decodeInjectedMessage(t, subPre.String())
	if !strings.Contains(subMsg, "shared bug") || !strings.Contains(subMsg, "FuncA") {
		t.Fatalf("subagent should get its own isolated hints, got: %s", subMsg)
	}
}

func TestStopContinuationLoopGuardTerminationReasonsAndSync(t *testing.T) {
	neutralizeEnv(t)
	var syncHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		syncHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pushed":0}`))
	}))
	defer srv.Close()

	repo := t.TempDir()
	initTestRepo(t, repo, map[string]string{"a.go": "package main\n"})
	t.Setenv("RECARTO_SYNC_URL", srv.URL)
	t.Setenv("RECARTO_SYNC_KEY", "test-key")

	a := openRepoApp(t, repo, nil)
	ctx := context.Background()

	// Start conv-stop and record 3 edits.
	if err := agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindSessionStart,
		strings.NewReader(`{"conversationId":"conv-stop","cwd":"`+repo+`"}`), io.Discard); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindPostEdit, strings.NewReader(fmt.Sprintf(
			`{"conversationId":"conv-stop","cwd":%q,"stepIdx":%d,"toolCall":{"name":"edit_file","args":{"Path":"a.go"}}}`, repo, i+1)), io.Discard); err != nil {
			t.Fatal(err)
		}
	}

	// First normal Stop (executionNum=0, continuationActive=false) -> decision: "continue".
	var stopOut1 bytes.Buffer
	if err := agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindStop,
		strings.NewReader(`{"conversationId":"conv-stop","cwd":"`+repo+`","executionNum":0,"continuationActive":false,"terminationReason":"NO_TOOL_CALL"}`), &stopOut1); err != nil {
		t.Fatal(err)
	}
	var resp1 map[string]any
	if err := json.Unmarshal(stopOut1.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal stop1: %v", err)
	}
	if resp1["decision"] != "continue" || resp1["reason"] == "" {
		t.Fatalf("stop1 = %v, want decision=continue with reason", resp1)
	}
	if syncHits == 0 {
		t.Errorf("expected HTTP sync push on Stop")
	}

	// Follow-up Stop under agy 1.5.19 (continuationActive=false, executionNum=1) -> must allow stop with {}.
	var stopOut2 bytes.Buffer
	if err := agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindStop,
		strings.NewReader(`{"conversationId":"conv-stop","cwd":"`+repo+`","executionNum":1,"continuationActive":false,"terminationReason":"NO_TOOL_CALL"}`), &stopOut2); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stopOut2.String()) != "{}" {
		t.Fatalf("follow-up Stop = %q, want {}", stopOut2.String())
	}

	// Non-normal terminationReason (e.g. USER_CANCELED) never blocks even with 3+ edits.
	_ = agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindSessionStart,
		strings.NewReader(`{"conversationId":"conv-cancel","cwd":"`+repo+`"}`), io.Discard)
	for i := range 3 {
		_ = agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindPostEdit, strings.NewReader(fmt.Sprintf(
			`{"conversationId":"conv-cancel","cwd":%q,"stepIdx":%d,"toolCall":{"name":"edit_file","args":{"Path":"a.go"}}}`, repo, i+1)), io.Discard)
	}
	var stopCancel bytes.Buffer
	if err := agents.RunHook(ctx, agents.Opened(a), &Adapter{}, agents.KindStop,
		strings.NewReader(`{"conversationId":"conv-cancel","cwd":"`+repo+`","executionNum":0,"continuationActive":false,"terminationReason":"USER_CANCELED"}`), &stopCancel); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stopCancel.String()) != "{}" {
		t.Fatalf("USER_CANCELED Stop = %q, want {}", stopCancel.String())
	}
	var endedAt int64
	if err := a.Store.DB.QueryRow(`SELECT ended_at FROM sessions WHERE id = 'conv-cancel'`).Scan(&endedAt); err != nil || endedAt == 0 {
		t.Fatalf("conv-cancel session not closed: endedAt=%d err=%v", endedAt, err)
	}
}

func TestTaskContextAndDeferredHintsSharePreInvocation(t *testing.T) {
	neutralizeEnv(t)
	repo := t.TempDir()
	const code = "package main\nfunc BuildIndex() {}\n"
	initTestRepo(t, repo, map[string]string{"main.go": code})
	a := openRepoApp(t, repo, nil)
	ad := &Adapter{Clock: a.Clock}
	ctx := context.Background()
	if err := a.Graph.IndexFile(ctx, a.Git.Worktree, "main.go", []byte(code), 1, int64(len(code))); err != nil {
		t.Fatal(err)
	}
	if err := ad.enqueuePending("test", pendingItem{Kind: "hint", Text: "earlier edit"}); err != nil {
		t.Fatal(err)
	}
	opened := 0
	open := func(ev agents.Event) (*app.App, error) {
		opened++
		if ev.WorkDir != repo || ev.Kind != agents.KindTaskContext || ev.SessionID != "test" {
			t.Fatalf("open event: %+v", ev)
		}
		return a, nil
	}
	run := func(n int) string {
		t.Helper()
		in, _ := json.Marshal(map[string]any{"workspacePaths": []string{repo}, "conversationId": "test", "lastUserInput": "Fix BuildIndex()", "invocationNum": n})
		var out bytes.Buffer
		if err := ad.PreInvocation(ctx, open, bytes.NewReader(in), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	first := decodeInjectedMessage(t, run(0))
	if !strings.Contains(first, "BuildIndex") || !strings.Contains(first, "earlier edit") || opened != 1 {
		t.Fatalf("first: %q opens=%d", first, opened)
	}
	if again := run(1); strings.TrimSpace(again) != "{}" || opened != 1 {
		t.Fatalf("continuation: %q opens=%d", again, opened)
	}
}
