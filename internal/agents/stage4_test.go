package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
)

func TestStage4SymbolOnlyDeferredLearningSurfacing(t *testing.T) {
	a, dir := newTreeApp(t)
	ctx := context.Background()

	src := []byte("package p\n\nfunc RetryHelper() int { return 1 }\n")
	writeIndexed(t, a, "retry.go", src)

	learnID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:   memory.KindLearning,
		Title:  "RetryHelper uses jitter",
		Body:   "RetryHelper backs off with full jitter",
		Branch: a.Git.Branch,
		Refs:   []memory.Ref{{Type: memory.RefSymbol, Value: "RetryHelper"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	blk := start(t, a, "s1", "startup")
	if strings.Contains(blk, "RetryHelper uses jitter") {
		t.Fatalf("SessionStart must defer non-pinned symbol-anchored learning:\n%s", blk)
	}
	if n, err := a.Ledger.Get(ctx, "session:s1", shownMetric+learnID); err != nil || n != 0 {
		t.Fatalf("deferred learning should stay unmarked at SessionStart: n=%d, err=%v", n, err)
	}

	// post-read surfaces the symbol-only learning with [xxxxxxxx], then dedups.
	read1 := handle(t, a, Event{Kind: KindPostRead, SessionID: "s1", FilePath: filepath.Join(dir, "retry.go")})
	wantTag := shortIDTag(learnID)
	if !strings.Contains(read1, "📚 prior learning for retry.go: "+wantTag+"RetryHelper uses jitter") {
		t.Fatalf("post-read did not surface symbol-only learning:\n%s", read1)
	}
	if read2 := handle(t, a, Event{Kind: KindPostRead, SessionID: "s1", FilePath: filepath.Join(dir, "retry.go")}); read2 != "" {
		t.Fatalf("second post-read was not deduped:\n%s", read2)
	}

	// Fresh session: post-edit surfaces it once, then dedups.
	start(t, a, "s2", "startup")
	edit1 := handle(t, a, Event{Kind: KindPostEdit, SessionID: "s2", FilePath: filepath.Join(dir, "retry.go")})
	if !strings.Contains(edit1, "📚 prior learning for retry.go: "+wantTag+"RetryHelper uses jitter") {
		t.Fatalf("post-edit did not surface symbol-only learning:\n%s", edit1)
	}
	if edit2 := handle(t, a, Event{Kind: KindPostEdit, SessionID: "s2", FilePath: filepath.Join(dir, "retry.go")}); edit2 != "" {
		t.Fatalf("second post-edit was not deduped:\n%s", edit2)
	}
}

func TestStage4TrustFramingGroupingAndBudgets(t *testing.T) {
	// Standing-only and todo-only omit Prior observations.
	pref := memory.RecallResult{Record: &memory.Record{ID: "019f2cd8-0001-7abf-90ea-b1fe11111111", Kind: memory.KindPreference, Title: "use tabs"}}
	todo := memory.RecallResult{Record: &memory.Record{ID: "019f2cd8-0002-7abf-90ea-b1fe22222222", Kind: memory.KindTodo, Title: "fix lint"}}
	standingOnly, _ := formatMemories([]memory.RecallResult{pref}, nil, 1500, true)
	if !strings.Contains(standingOnly, "Standing rules:") || strings.Contains(standingOnly, "Prior observations") {
		t.Fatalf("standing-only framing wrong:\n%s", standingOnly)
	}
	todoOnly, _ := formatMemories([]memory.RecallResult{todo}, nil, 1500, true)
	if !strings.Contains(todoOnly, "Open todos:") || strings.Contains(todoOnly, "Prior observations") {
		t.Fatalf("todo-only framing wrong:\n%s", todoOnly)
	}

	// Bug-only with memory-tools on vs off (single-repo).
	bug := &memory.Record{ID: "019f2cd8-0003-7abf-90ea-b1fe33333333", Kind: memory.KindBug, Title: "nil deref"}
	bugOn, _ := formatMemories(nil, []*memory.Record{bug}, 1500, true)
	if !strings.Contains(bugOn, "Prior observations") || !strings.Contains(bugOn, "rate_memory") ||
		!strings.Contains(bugOn, "Recent bugs (recarto MCP tool `search_bugs` for detail):\n- [33333333] nil deref") {
		t.Fatalf("bug-only with memory-tools on:\n%s", bugOn)
	}
	bugOff, _ := formatMemories(nil, []*memory.Record{bug}, 1500, false)
	if !strings.Contains(bugOff, "Prior observations") || strings.Contains(bugOff, "rate_memory") ||
		strings.Contains(bugOff, "search_bugs") || !strings.Contains(bugOff, "Recent bugs:\n- [33333333] nil deref") {
		t.Fatalf("bug-only with memory-tools off:\n%s", bugOff)
	}

	// Bug-only under budget smaller than framing (RECARTO_SESSION_BUDGET=40) drops bugs cleanly.
	for _, memTools := range []bool{true, false} {
		a := newTestApp(t, "main")
		t.Setenv("RECARTO_SESSION_BUDGET", "40")
		if !memTools {
			a.Features = off(features.SessionMemories)
		}
		bID := recordBug(t, a, "tight budget bug", "fix")
		blk := start(t, a, "s-tight", "startup")
		if strings.Contains(blk, "Prior observations") || strings.Contains(blk, "tight budget bug") {
			t.Fatalf("budget=40 should drop bugs and framing (SessionMemories=%v):\n%s", memTools, blk)
		}
		if n, err := a.Ledger.Get(context.Background(), "session:s-tight", shownMetric+bID); err != nil || n != 0 {
			t.Fatalf("dropped bug must remain unmarked in ledger: n=%d err=%v", n, err)
		}
	}

	// Standing preferences + recent bugs startup-drop / resume consistency.
	t.Run("standing_plus_bugs_resume_consistency", func(t *testing.T) {
		a := newTestApp(t, "main")
		ctx := context.Background()
		t.Setenv("RECARTO_SESSION_BUDGET", "550") // budgetCap = 166
		for i := range 6 {
			if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
				Kind:   memory.KindPreference,
				Title:  fmt.Sprintf("pref-%d", i),
				Body:   strings.Repeat(fmt.Sprintf("word%d ", i), 25),
				Branch: a.Git.Branch,
			}); err != nil {
				t.Fatal(err)
			}
		}
		recordBug(t, a, "recent bug one", "fix")
		blk := start(t, a, "s-pref", "startup")
		if !strings.Contains(blk, "Standing rules:") || !strings.Contains(blk, "Prior observations") || !strings.Contains(blk, "recent bug one") {
			t.Fatalf("expected standing rules + framed recent bug:\n%s", blk)
		}
		if res := start(t, a, "s-pref", "resume"); res != "" {
			t.Fatalf("resume must not inject startup-dropped preferences:\n%s", res)
		}
	})

	// Long dispute caveats in repo + workspace under tight budget + resume.
	t.Run("long_dispute_caveats_budget_and_resume", func(t *testing.T) {
		a := newWorkspaceTestApp(t, "main")
		ctx := context.Background()
		t.Setenv("RECARTO_SESSION_BUDGET", "520")
		longReason := strings.Repeat("disputed reason ", 150) // >2000 chars

		id1, _, _, _ := a.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindDecision, Title: "repo dec 1", Body: "body one", Branch: a.Git.Branch})
		id2, _, _, _ := a.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindDecision, Title: "repo dec 2", Body: strings.Repeat("extra ", 60), Branch: a.Git.Branch})
		_, _ = a.Engine.Rate(ctx, memory.RateInput{ID: id1, SessionID: "r1", Verdict: memory.VerdictIncorrect, Reason: longReason})
		_, _ = a.Engine.Rate(ctx, memory.RateInput{ID: id2, SessionID: "r2", Verdict: memory.VerdictIncorrect, Reason: longReason})

		ws1, _, _, _ := a.Workspace.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindDecision, Title: "ws dec 1", Body: "ws body one"})
		ws2, _, _, _ := a.Workspace.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindDecision, Title: "ws dec 2", Body: strings.Repeat("ws extra ", 60)})
		_, _ = a.Workspace.Engine.Rate(ctx, memory.RateInput{ID: ws1, SessionID: "w1", Verdict: memory.VerdictIncorrect, Reason: longReason})
		_, _ = a.Workspace.Engine.Rate(ctx, memory.RateInput{ID: ws2, SessionID: "w2", Verdict: memory.VerdictIncorrect, Reason: longReason})

		blk := start(t, a, "s-disp", "startup")
		if strings.Contains(blk, strings.Repeat("disputed reason ", 20)) {
			t.Fatalf("dispute caveat was not clipped to caveatMax:\n%s", blk)
		}
		if res := start(t, a, "s-disp", "resume"); res != "" {
			t.Fatalf("resume must not inject startup-dropped disputed memories:\n%s", res)
		}
	})
}

func TestStage4MultiRepoAndSharedBugFraming(t *testing.T) {
	// Shared multi-repo bug-only with memory-tools on and off.
	for _, tools := range []bool{true, false} {
		s := newScratch(t)
		r1 := s.goRepo("repo-a")
		a := s.open(s.folder, r1)
		if !tools {
			a.Features = off(features.MemoryTools)
		}
		remember(t, rc(t, a, r1), memory.KindBug, "shared bug one", "x")
		blk := start(t, a, "s-shared", "startup")
		if !strings.Contains(blk, "Prior observations") || !strings.Contains(blk, "shared bug one") {
			t.Fatalf("tools=%v missing framed bug:\n%s", tools, blk)
		}
		if tools != strings.Contains(blk, "rate_memory") || tools != strings.Contains(blk, "search_bugs") {
			t.Fatalf("tools=%v gating wrong:\n%s", tools, blk)
		}
	}

	// Git repo with RECARTO_REPOS keeps single "Also serving repos:" line.
	s := newScratch(t)
	mainRepo := s.goRepo("main-repo")
	extraRepo := s.goRepo("extra-repo")
	a := s.open(mainRepo, extraRepo)
	blk := start(t, a, "s-git", "startup")
	if !strings.Contains(blk, "Also serving repos: extra-repo") {
		t.Fatalf("git repo with RECARTO_REPOS lost Also serving repos line:\n%s", blk)
	}
}

func TestStage4PostReadEditInlineCaveats(t *testing.T) {
	a, dir := newTreeApp(t)
	ctx := context.Background()

	src1 := []byte("package p\n\nfunc Alpha() int { return 1 }\n\nfunc Beta() int { return 2 }\n")
	writeIndexed(t, a, "alpha.go", src1)

	// 1. Disputed + drifted memory: dispute takes precedence over drift.
	dnrID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDoNotRepeat, Title: "never change Alpha", Body: "Alpha must return 1",
		Branch: a.Git.Branch, Worktree: a.Git.Worktree,
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "alpha.go"}, {Type: memory.RefSymbol, Value: "Alpha"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Engine.Rate(ctx, memory.RateInput{
		ID: dnrID, SessionID: "other", Verdict: memory.VerdictOutdated, Reason: "Alpha was refactored",
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Drifted-only bug and todo anchored to Beta.
	bugID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindBug, Title: "Beta overflow", Body: "Beta overflow — fix: check bounds",
		Branch: a.Git.Branch, Worktree: a.Git.Worktree, Extra: map[string]any{"fix": "check bounds"},
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "alpha.go"}, {Type: memory.RefSymbol, Value: "Beta"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	todoID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindTodo, Title: "refactor Beta", Body: "split Beta",
		Branch: a.Git.Branch, Worktree: a.Git.Worktree,
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "alpha.go"}, {Type: memory.RefSymbol, Value: "Beta"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Edit alpha.go on disk and reindex in session s-edit: handlePostEdit reindexes BEFORE anchoredNotes,
	// so drift caveats appear immediately on that post-edit!
	src2 := []byte("package p\n\nfunc Alpha() int { return 99 }\n\nfunc Beta() int { return 99 }\n")
	if err := os.WriteFile(filepath.Join(dir, "alpha.go"), src2, 0o644); err != nil {
		t.Fatal(err)
	}
	editOut := handle(t, a, Event{Kind: KindPostEdit, SessionID: "s-edit", FilePath: filepath.Join(dir, "alpha.go")})
	if !strings.Contains(editOut, shortIDTag(dnrID)+"never change Alpha — ⚠ pinned memory disputed (1 sessions): Alpha was refactored") ||
		strings.Contains(editOut, "never change Alpha — ⚠ anchored code changed") {
		t.Fatalf("expected dispute precedence on post-edit:\n%s", editOut)
	}
	if !strings.Contains(editOut, shortIDTag(bugID)+"Beta overflow — fix: check bounds — ⚠ anchored code changed since last verified: Beta — verify and call the recarto MCP tool `rate_memory`") {
		t.Fatalf("expected drifted bug caveat on post-edit:\n%s", editOut)
	}
	if !strings.Contains(editOut, shortIDTag(todoID)+"refactor Beta — ⚠ anchored code changed since last verified: Beta") {
		t.Fatalf("expected drifted todo caveat on post-edit:\n%s", editOut)
	}
	// Second edit in same session is deduped.
	if editOut2 := handle(t, a, Event{Kind: KindPostEdit, SessionID: "s-edit", FilePath: filepath.Join(dir, "alpha.go")}); editOut2 != "" {
		t.Fatalf("second post-edit was not deduped:\n%s", editOut2)
	}

	// Fresh session with memory-tools off: post-read omits rate_memory from drift caveat.
	a.Features = off(features.MemoryTools)
	readOff := handle(t, a, Event{Kind: KindPostRead, SessionID: "s-read-off", FilePath: filepath.Join(dir, "alpha.go")})
	if !strings.Contains(readOff, "⚠ anchored code changed since last verified: Beta — verify") || strings.Contains(readOff, "rate_memory") {
		t.Fatalf("memory-tools off should omit rate_memory from drift caveat:\n%s", readOff)
	}
}

func TestStage4SearchHintCompactIDAndCap(t *testing.T) {
	a := newTestApp(t, "main")
	indexSource(t, a, "h.go", "package p\n\nfunc BigSearchTarget() {}\n")
	var bugIDs []string
	for i := range 6 {
		id := recordBug(t, a, fmt.Sprintf("bug-%d %s", i, strings.Repeat("x", 110)), "fix",
			memory.Ref{Type: memory.RefSymbol, Value: "BigSearchTarget"})
		bugIDs = append(bugIDs, id)
	}
	hint := grepHint(t, a, "s-hint", "BigSearchTarget")
	if len(hint) > hintMax {
		t.Fatalf("search hint exceeded hintMax (%d > %d):\n%s", len(hint), hintMax, hint)
	}
	if !strings.Contains(hint, "["+ids.Short(bugIDs[0])+"]") {
		t.Fatalf("search hint missing compact ID tag:\n%s", hint)
	}
	_ = ledger.EstimateTokens(hint)
}
