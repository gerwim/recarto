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

	pinnedID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:   memory.KindLearning,
		Title:  "RetryHelper pinned invariant",
		Body:   "RetryHelper must stay idempotent",
		Branch: a.Git.Branch,
		Pinned: true,
		Refs:   []memory.Ref{{Type: memory.RefSymbol, Value: "RetryHelper"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	blk := start(t, a, "s1", "startup")
	if strings.Contains(blk, "RetryHelper uses jitter") {
		t.Fatalf("SessionStart must defer non-pinned symbol-anchored learning:\n%s", blk)
	}
	if !strings.Contains(blk, "RetryHelper pinned invariant") {
		t.Fatalf("SessionStart must not defer pinned symbol-anchored learning:\n%s", blk)
	}
	if n, err := a.Ledger.Get(ctx, "session:s1", shownMetric+learnID); err != nil || n != 0 {
		t.Fatalf("deferred learning should stay unmarked at SessionStart: n=%d, err=%v", n, err)
	}
	if n, err := a.Ledger.Get(ctx, "session:s1", shownMetric+pinnedID); err != nil || n != 1 {
		t.Fatalf("pinned symbol learning should be marked shown at SessionStart: n=%d, err=%v", n, err)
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

	// Bug-only under budget smaller than framing drops bugs cleanly.
	for _, tc := range []struct {
		name     string
		budget   string
		disabled []*features.Feature
	}{
		{"mem_tools_on", "40", nil},
		{"mem_tools_off", "20", []*features.Feature{features.MemoryTools}},
		{"session_memories_off", "40", []*features.Feature{features.SessionMemories}},
	} {
		a := newTestApp(t, "main")
		t.Setenv("RECARTO_SESSION_BUDGET", tc.budget)
		if len(tc.disabled) > 0 {
			a.Features = off(tc.disabled...)
		}
		bID := recordBug(t, a, "tight budget bug", "fix")
		blk := start(t, a, "s-tight", "startup")
		if strings.Contains(blk, "Prior observations") || strings.Contains(blk, "tight budget bug") {
			t.Fatalf("%s: budget=%s should drop bugs and framing:\n%s", tc.name, tc.budget, blk)
		}
		if n, err := a.Ledger.Get(context.Background(), "session:s-tight", shownMetric+bID); err != nil || n != 0 {
			t.Fatalf("%s: dropped bug must remain unmarked in ledger: n=%d err=%v", tc.name, n, err)
		}
	}

	// Standing preferences + recent bugs startup-drop / resume consistency.
	t.Run("standing_plus_bugs_resume_consistency", func(t *testing.T) {
		a := newTestApp(t, "main")
		ctx := context.Background()
		t.Setenv("RECARTO_SESSION_BUDGET", "550") // budgetCap = 166
		var prefIDs []string
		for i := range 6 {
			id, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
				Kind:   memory.KindPreference,
				Title:  fmt.Sprintf("pref-%d", i),
				Body:   strings.Repeat(fmt.Sprintf("word%d ", i), 25),
				Branch: a.Git.Branch,
			})
			if err != nil {
				t.Fatal(err)
			}
			prefIDs = append(prefIDs, id)
		}
		recordBug(t, a, "recent bug one", "fix")
		blk := start(t, a, "s-pref", "startup")
		if !strings.Contains(blk, "Standing rules:") || !strings.Contains(blk, "Prior observations") || !strings.Contains(blk, "recent bug one") {
			t.Fatalf("expected standing rules + framed recent bug:\n%s", blk)
		}
		droppedCount := 0
		for i, id := range prefIDs {
			title := fmt.Sprintf("pref-%d", i)
			inBlk := strings.Contains(blk, title)
			shown, err := a.Ledger.Get(ctx, "session:s-pref", shownMetric+id)
			if err != nil {
				t.Fatal(err)
			}
			if !inBlk {
				droppedCount++
				if shown != 0 {
					t.Fatalf("dropped %s must remain unmarked in ledger, got %d", title, shown)
				}
			}
		}
		if droppedCount == 0 {
			t.Fatalf("expected at least one pref-N dropped under tight budget:\n%s", blk)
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

		mustRecRate := func(eng *memory.Engine, nm memory.NewMemory, sess string) string {
			id, _, _, err := eng.Record(ctx, nm)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := eng.Rate(ctx, memory.RateInput{ID: id, SessionID: sess, Verdict: memory.VerdictIncorrect, Reason: longReason}); err != nil {
				t.Fatal(err)
			}
			return id
		}

		id1 := mustRecRate(a.Engine, memory.NewMemory{Kind: memory.KindDecision, Title: "repo dec 1", Body: "body one", Branch: a.Git.Branch}, "r1")
		id2 := mustRecRate(a.Engine, memory.NewMemory{Kind: memory.KindDecision, Title: "repo dec 2", Body: strings.Repeat("extra ", 60), Branch: a.Git.Branch}, "r2")
		ws1 := mustRecRate(a.Workspace.Engine, memory.NewMemory{Kind: memory.KindDecision, Title: "ws dec 1", Body: "ws body one"}, "w1")
		ws2 := mustRecRate(a.Workspace.Engine, memory.NewMemory{Kind: memory.KindDecision, Title: "ws dec 2", Body: strings.Repeat("ws extra ", 60)}, "w2")

		blk := start(t, a, "s-disp", "startup")
		if !strings.Contains(blk, "repo dec") || !strings.Contains(blk, "ws dec") {
			t.Fatalf("expected at least one repo and one workspace disputed memory:\n%s", blk)
		}
		if !strings.Contains(blk, "⚠ disputed") {
			t.Fatalf("expected clipped ⚠ disputed caveat in startup block:\n%s", blk)
		}
		if strings.Contains(blk, strings.Repeat("disputed reason ", 20)) {
			t.Fatalf("dispute caveat was not clipped to caveatMax:\n%s", blk)
		}
		dropped := 0
		for _, title := range []string{"repo dec 1", "repo dec 2", "ws dec 1", "ws dec 2"} {
			if !strings.Contains(blk, title) {
				dropped++
			}
		}
		_, _, _, _ = id1, id2, ws1, ws2
		if dropped == 0 {
			t.Fatalf("expected at least one disputed memory dropped under tight budget:\n%s", blk)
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
	if !strings.Contains(blk, "Also serving repos: extra-repo") || strings.Count(blk, "Also serving repos:") != 1 {
		t.Fatalf("git repo with RECARTO_REPOS must have single Also serving repos line:\n%s", blk)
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
	if !strings.Contains(hint, "Known bugs in this code") {
		t.Fatalf("search hint missing heading:\n%s", hint)
	}
	rendered := 0
	for _, id := range bugIDs {
		if strings.Contains(hint, "["+ids.Short(id)+"]") {
			rendered++
		}
	}
	if rendered == 0 || rendered >= len(bugIDs) {
		t.Fatalf("expected partial capped bug list (1..%d), rendered %d:\n%s", len(bugIDs)-1, rendered, hint)
	}
}

func TestStage4CrossFileSymbolDoesNotBurnDedup(t *testing.T) {
	a, dir := newTreeApp(t)
	ctx := context.Background()

	writeIndexed(t, a, "a.go", []byte("package p\n\nfunc New() int { return 1 }\n"))
	writeIndexed(t, a, "b.go", []byte("package p\n\nfunc New() int { return 2 }\nfunc OnlySym() int { return 3 }\n"))

	aMemID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:   memory.KindLearning,
		Title:  "a.go New invariant",
		Body:   "a.go New must stay pure",
		Branch: a.Git.Branch,
		Refs: []memory.Ref{
			{Type: memory.RefFile, Value: "a.go"},
			{Type: memory.RefSymbol, Value: "New"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	symOnlyID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:   memory.KindLearning,
		Title:  "OnlySym note",
		Body:   "OnlySym is pure symbol-only",
		Branch: a.Git.Branch,
		Refs:   []memory.Ref{{Type: memory.RefSymbol, Value: "OnlySym"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	start(t, a, "s-cross", "startup")

	// Reading b.go surfaces OnlySym, must NOT surface a.go's memory via shared symbol New,
	// and must leave aMemID unmarked in the session dedup ledger.
	readB := handle(t, a, Event{Kind: KindPostRead, SessionID: "s-cross", FilePath: filepath.Join(dir, "b.go")})
	if strings.Contains(readB, "a.go New invariant") {
		t.Fatalf("post-read on b.go surfaced a.go-anchored memory:\n%s", readB)
	}
	if !strings.Contains(readB, shortIDTag(symOnlyID)+"OnlySym note") {
		t.Fatalf("post-read on b.go should still surface pure symbol-only memory:\n%s", readB)
	}
	if n, err := a.Ledger.Get(ctx, "session:s-cross", shownMetric+aMemID); err != nil || n != 0 {
		t.Fatalf("cross-file symbol must not burn dedup slot: n=%d err=%v", n, err)
	}

	// Editing b.go also must not surface aMemID.
	editB := handle(t, a, Event{Kind: KindPostEdit, SessionID: "s-cross", FilePath: filepath.Join(dir, "b.go")})
	if strings.Contains(editB, "a.go New invariant") {
		t.Fatalf("post-edit on b.go surfaced a.go-anchored memory:\n%s", editB)
	}

	// Subsequently reading a.go surfaces aMemID once, then dedups.
	readA1 := handle(t, a, Event{Kind: KindPostRead, SessionID: "s-cross", FilePath: filepath.Join(dir, "a.go")})
	if !strings.Contains(readA1, shortIDTag(aMemID)+"a.go New invariant") {
		t.Fatalf("post-read on a.go did not surface a.go-anchored memory:\n%s", readA1)
	}
	if readA2 := handle(t, a, Event{Kind: KindPostRead, SessionID: "s-cross", FilePath: filepath.Join(dir, "a.go")}); readA2 != "" {
		t.Fatalf("second post-read on a.go was not deduped:\n%s", readA2)
	}
}
