package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
)

func checkBudget(t *testing.T, value any, used, limit int) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if want := ledger.EstimateTokensCeil(string(data)); used != want || used > limit {
		t.Fatalf("budget_used %d, actual %d, limit %d for %s", used, want, limit, data)
	}
}

func TestRecallOneBudgetAcrossReposAndWorkspace(t *testing.T) {
	a, _, _ := servedApp(t, "team")
	ctx := context.Background()
	stores := []*memory.Engine{a.Repos[0].Engine, a.Repos[1].Engine, a.Workspace.Engine}
	for _, eng := range stores {
		_, _, _, err := eng.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Title: "RecalcIndex", Body: "RecalcIndex " + strings.Repeat("λ", 60), Source: "cli"})
		if err != nil {
			t.Fatal(err)
		}
	}
	small, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: "RecalcIndex", TokenBudget: 140})
	if err != nil || small.Count != 1 || !small.Truncated || small.Memories[0].BodyTruncated {
		t.Fatalf("budget across stores: %+v %v", small, err)
	}
	checkBudget(t, small, small.BudgetUsed, 140)
	limited, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: "RecalcIndex", Limit: 1})
	if err != nil || limited.Count != 1 || !limited.Truncated {
		t.Fatalf("global limit: %+v %v", limited, err)
	}
	checkBudget(t, limited, limited.BudgetUsed, memory.DefaultRecallBudget)
	var stamped int
	for _, st := range []*sql.DB{a.Repos[0].Store.DB, a.Repos[1].Store.DB, a.Workspace.Store.DB} {
		var n int
		if err := st.QueryRow("SELECT sum(recall_count) FROM memories").Scan(&n); err != nil {
			t.Fatal(err)
		}
		stamped += n
	}
	if stamped != 2 {
		t.Fatalf("stamped %d memories, only 2 were delivered", stamped)
	}
}

func TestRecallClipsEscapedUnicodeWithoutMutatingMemory(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	body := "EscapeSequence " + strings.Repeat("🌔\"\\\n<>", 300)
	m, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "learning", Title: "EscapeSequence", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	got, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: "EscapeSequence", TokenBudget: 125})
	if err != nil || got.Count != 1 || !got.Truncated || !got.Memories[0].BodyTruncated {
		t.Fatalf("expected partial memory: %+v %v", got, err)
	}
	checkBudget(t, got, got.BudgetUsed, 125)
	if s := got.Memories[0].Body; s == "" || !utf8.ValidString(s) || !strings.HasPrefix(body, s) {
		t.Errorf("bad prefix: %q", s)
	}
	full, err := getMemory(ctx, a, GetMemoryInput{ID: m.ID})
	if err != nil || !full.Found || full.Memory.Body != body || full.Memory.BodyTruncated {
		t.Fatalf("full memory unavailable: %+v %v", full, err)
	}
	tiny, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: "EscapeSequence", TokenBudget: 32})
	if err != nil || !tiny.Truncated || tiny.Count != 0 {
		t.Fatalf("no room for metadata should report truncation: %+v %v", tiny, err)
	}
	checkBudget(t, tiny, tiny.BudgetUsed, 32)
}

func TestListPreviewsAndPagesMergedStores(t *testing.T) {
	a, _, _ := servedApp(t, "team")
	ctx := context.Background()
	stores := []*memory.Engine{a.Repos[0].Engine, a.Repos[1].Engine, a.Workspace.Engine}
	body := strings.Repeat("💡文", 200)
	for _, eng := range stores {
		if _, _, _, err := eng.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Title: "Unicode", Body: body, Source: "cli"}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for offset := 0; offset < len(stores); offset++ {
		out, err := listMemory(ctx, a, ListMemoryInput{Offset: offset, Limit: 2, TokenBudget: 155})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, 155)
		if out.Count != 1 || out.Truncated != (offset < len(stores)-1) {
			t.Fatalf("page %d: %+v", offset, out)
		}
		v := out.Memories[0]
		if seen[v.ID] || !v.BodyTruncated || !utf8.ValidString(v.Body) || !strings.HasPrefix(body, v.Body) || v.Repo+v.Scope == "" {
			t.Fatalf("bad preview: %+v", v)
		}
		seen[v.ID] = true
		full, err := getMemory(ctx, a, GetMemoryInput{ID: v.ID})
		if err != nil || !full.Found || full.Memory.Body != body || full.Memory.BodyTruncated {
			t.Fatalf("full memory: %+v %v", full, err)
		}
	}
	if _, err := listMemory(ctx, a, ListMemoryInput{Offset: -1}); err == nil {
		t.Fatal("negative offset accepted")
	}
}

func TestMemoryDetailIncludesBugCauseAndAnchors(t *testing.T) {
	a := taskApp(t)
	ctx := context.Background()
	bug, err := recordBug(ctx, a, RecordBugInput{ErrorMessage: "Purchase returns early", RootCause: "Missing check", File: "checkout.go", Symbols: []string{"Purchase"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := getMemory(ctx, a, GetMemoryInput{ID: bug.ID})
	if err != nil || !got.Found || got.Memory.RootCause != "Missing check" || strings.Join(got.Memory.Files, ",") != "checkout.go" || strings.Join(got.Memory.Symbols, ",") != "Purchase" {
		t.Fatalf("bug details = %+v, %v", got.Memory, err)
	}
}

func TestTaskAndRecallShowMatchingPassage(t *testing.T) {
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	indexBudgetFile(t, a, "package example\n")
	ctx := t.Context()
	const title = "Release checklist"
	const answer = "Never renew the CaféWorkerLease after shutdown."
	body := strings.Repeat("Inspect configuration and deployment logs. 🌒\n", 70) + answer
	note, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "learning", Title: title, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	const task = "CafeWorkerLease"
	out, err := GetTaskContext(ctx, a, TaskContextInput{Task: task, TokenBudget: 180})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, out, out.BudgetUsed, 180)
	if len(out.Memories) != 1 || !strings.Contains(out.Memories[0].Excerpt, answer) {
		t.Fatalf("missing answer near end of note: %+v", out.Memories)
	}
	snippet := out.Memories[0].Excerpt
	if !utf8.ValidString(snippet) || !strings.HasPrefix(snippet, "…") || len(snippet) > 223 {
		t.Errorf("bad excerpt %q", snippet)
	}
	recalled, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: task, TokenBudget: 135})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, recalled, recalled.BudgetUsed, 135)
	if recalled.Count != 1 || !recalled.Memories[0].BodyTruncated || !strings.Contains(recalled.Memories[0].Body, answer) {
		t.Fatalf("matching part of oversized memory was lost: %+v", recalled.Memories)
	}
	want := ledger.EstimateTokens(title+" "+snippet) + ledger.EstimateTokens(title+" "+recalled.Memories[0].Body)
	var count int
	if err := a.Store.DB.QueryRow(`SELECT value FROM counters WHERE scope='lifetime' AND metric='recall_tokens_injected'`).Scan(&count); err != nil || count != want {
		t.Errorf("delivered tokens=%d, want %d: %v", count, want, err)
	}
	full, err := getMemory(ctx, a, GetMemoryInput{ID: note.ID})
	if err != nil || !full.Found || full.Memory.Body != body {
		t.Fatal("reading excerpts changed the stored memory")
	}
}

func TestRecallPinnedGuardrailReservesBudgetForLongTaskExcerptsAndFiltersMissingDetails(t *testing.T) {
	t.Setenv("RECARTO_RECALL_FLOOR", "1")
	t.Setenv("RECARTO_SEMANTIC", "1")
	a := newTestApp(t, "main")
	ctx := t.Context()

	// 1. A large unmatched pinned do_not_repeat guardrail must not starve a long
	// task-matching engineering note at a 550-token budget, and fitMemory should
	// surface the labelled Fix answer after a symptom match.
	pinBody := "Never combine deferred foreign keys with dropped secondary indexes. " + strings.Repeat("Guardrail detail sentence about bulk table writes. ", 30)
	if _, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "do_not_repeat", Title: "Bulk FK guardrail", Body: pinBody, Pinned: true,
	}); err != nil {
		t.Fatal(err)
	}
	const remedy = "Fix: read PRAGMA user_version first before acquiring BEGIN IMMEDIATE so concurrent readers stay lock-free."
	longNote := "Two processes writing the SQLite cache at once threw database is locked errors during startup. " +
		strings.Repeat("Background trace line from concurrent worker processes opening the store. ", 4) + "\n\n" + remedy +
		"\n\n" + strings.Repeat("Additional verification notes from concurrent stress runs on Linux. ", 15)
	target, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "learning", Title: "Concurrent SQLite startup lock", Body: longNote,
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := recallMemory(ctx, a, RecallMemoryInput{
		TaskHint:    "two processes writing the SQLite cache at once throws a lock error",
		TokenBudget: 550,
	})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, got, got.BudgetUsed, 550)
	if got.Count < 2 || got.Memories[0].Kind != "do_not_repeat" || got.Memories[1].ID != target.ID {
		t.Fatalf("expected clipped pin followed by excerpted task match, got %+v", got.Memories)
	}
	if !got.Memories[1].BodyTruncated || !strings.Contains(got.Memories[1].Body, "read PRAGMA user_version first") {
		t.Fatalf("expected labelled Fix excerpt on overflowing second memory, got %q", got.Memories[1].Body)
	}

	// 2. Plain-question recall_memory filters short notes missing the requested
	// quantity/qualifier while retaining supported questions on the same note.
	b := newTestApp(t, "main")
	cookie, err := recordMemory(ctx, b, RecordMemoryInput{
		Kind:  "decision",
		Title: "Django cookie sessions",
		Body:  "The signed session store calls signing.loads on the key with the configured serializer. Its maximum age comes from get_session_cookie_age.",
	})
	if err != nil {
		t.Fatal(err)
	}
	sup, err := recallMemory(ctx, b, RecallMemoryInput{
		TaskHint: "What limits the age of a session when we read it back from a signed cookie?",
	})
	if err != nil || sup.Count != 1 || sup.Memories[0].ID != cookie.ID {
		t.Fatalf("supported question missed note: %+v %v", sup, err)
	}
	unrec, err := recallMemory(ctx, b, RecallMemoryInput{
		TaskHint: "How often is the cookie signing key rotated?",
	})
	if err != nil || unrec.Count != 0 {
		t.Fatalf("unrecorded quantity detail should be withheld, got %+v %v", unrec, err)
	}
}
