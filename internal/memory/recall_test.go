package memory

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

func TestMatchedOnDominantSignal(t *testing.T) {
	r := RecallResult{Signals: map[string]float64{
		"structural": 1.0, "lexical": 0, "recency": 0, "reinforcement": 0, "branch": 0,
	}}
	if got := r.MatchedOn(); len(got) != 1 || got[0] != "structural" {
		t.Fatalf("MatchedOn = %v, want [structural]", got)
	}

	none := RecallResult{Signals: map[string]float64{}}
	if got := none.MatchedOn(); got != nil {
		t.Fatalf("MatchedOn (no signals) = %v, want nil", got)
	}
}

func TestRecallReportsTruncation(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()
	// Distinct bodies (each leads with a unique nonsense token) so MinHash dedup
	// keeps them separate; all share the "shared keyword payload" phrase so they
	// are all lexical candidates for the query.
	uniques := []string{
		"alphaxq concurrency wal busy timeout immediate writer pool serialized mutex per connection",
		"bravoxq migration guarded user_version pragma idempotent first run lock serializes processes",
		"charliexq recall structural lexical recency reinforcement branch budget greedy selection order",
		"deltaxq synonym expansion identifier split camel snake kebab dotted token search text build",
		"echoxq minhash lsh band signature jaccard shingle near duplicate reinforce threshold confirm",
	}
	for i := 0; i < 5; i++ {
		_, _, _, _ = e.Record(ctx, NewMemory{Kind: KindLearning, Body: "shared keyword payload number " + strconv.Itoa(i) + " " + uniques[i]})
	}
	set, err := e.Recall(ctx, RecallQuery{TaskHint: "shared keyword payload", TokenBudget: 60})
	if err != nil {
		t.Fatal(err)
	}
	if !set.Truncated {
		t.Error("expected Truncated=true under a tiny budget")
	}
	if set.TokensUsed <= 0 {
		t.Error("expected positive TokensUsed")
	}
}

func TestRecallMinScoreFilters(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()
	_, _, _, _ = e.Record(ctx, NewMemory{Kind: KindLearning, Body: "exact relevant text"})
	set, _ := e.Recall(ctx, RecallQuery{TaskHint: "exact relevant text", MinScore: 0.999})
	if len(set.Results) != 0 {
		t.Errorf("MinScore=0.999 should exclude all, got %d", len(set.Results))
	}
}

func TestRecallStructuralBeatsLexical(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(10_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	// A: shares the query FILE (structural — strongest signal), weak words.
	structID, _, _, err := e.Record(ctx, NewMemory{
		Kind:   KindLearning,
		Title:  "store opens with pragmas",
		Body:   "open applies wal and busy timeout pragmas on every connection",
		Refs:   []Ref{{Type: RefFile, Value: "internal/store/store.go"}},
		Branch: "main",
		Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	// B: matches the query WORDS strongly but no shared ref.
	_, _, _, err = e.Record(ctx, NewMemory{
		Kind:   KindLearning,
		Title:  "auth session refresh",
		Body:   "auth session refresh token rotation auth session refresh",
		Refs:   []Ref{{Type: RefFile, Value: "internal/auth/session.go"}},
		Branch: "main",
		Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}

	set, err := e.Recall(ctx, RecallQuery{
		TaskHint:    "auth session refresh",              // favors B lexically
		Files:       []string{"internal/store/store.go"}, // favors A structurally
		Branch:      "main",
		TokenBudget: 100000,
	})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	if len(res) < 2 {
		t.Fatalf("expected both records, got %d", len(res))
	}
	if res[0].Record.ID != structID {
		t.Errorf("structural match should rank first; got %q (signals %+v)",
			res[0].Record.ID, res[0].Signals)
	}
}

func TestRecallDropsSuperseded(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(11_000_000)))
	ctx := context.Background()
	oldID, _, _, _ := e.Record(ctx, NewMemory{Kind: KindDecision,
		Body: "we will store markdown files committed in the repo",
		Refs: []Ref{{Type: RefFile, Value: "internal/export/render.go"}}})
	// Supersede it.
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision,
		Body:         "markdown is on-demand export only, sqlite is source of truth",
		Refs:         []Ref{{Type: RefFile, Value: "internal/export/render.go"}},
		SupersedesID: oldID}); err != nil {
		t.Fatal(err)
	}
	set, err := e.Recall(ctx, RecallQuery{
		Files: []string{"internal/export/render.go"}, TokenBudget: 100000})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	for _, r := range res {
		if r.Record.ID == oldID {
			t.Error("superseded record should not be recalled")
		}
	}
}

func TestRecallBudgetCapsAndPinsFirst(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(20_000_000)))
	ctx := context.Background()

	// One pinned do_not_repeat (always included, budget-exempt).
	dnrID, _, _, _ := e.Record(ctx, NewMemory{Kind: KindDoNotRepeat,
		Body: "never add a redundant toolchain directive to go.mod it breaks builds",
		Refs: []Ref{{Type: RefFile, Value: "go.mod"}}})

	// Five DISTINCT same-file learnings (distinct bodies so dedup does not
	// collapse them) — each ~20 tokens, so a tiny budget must exclude several.
	bodies := []string{
		"alpha concurrency wal busy timeout immediate writer pool serialized mutex per connection",
		"bravo migration guarded user_version pragma idempotent first run lock serializes processes",
		"charlie recall structural lexical recency reinforcement branch budget greedy selection order",
		"delta synonym expansion identifier split camel snake kebab dotted token search text build",
		"echo minhash lsh band signature jaccard shingle near duplicate reinforce threshold confirm",
	}
	for _, b := range bodies {
		if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning,
			Body: b,
			Refs: []Ref{{Type: RefFile, Value: "go.mod"}}}); err != nil {
			t.Fatal(err)
		}
	}

	set, err := e.Recall(ctx, RecallQuery{
		Files: []string{"go.mod"}, TokenBudget: 80})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results

	// Pin present despite the tiny budget; total recalled < 6 (some excluded).
	var sawPin bool
	for _, r := range res {
		if r.Record.ID == dnrID {
			sawPin = true
		}
	}
	if !sawPin {
		t.Error("pinned do_not_repeat must always be included")
	}
	if len(res) == 6 {
		t.Error("budget should have excluded some non-pinned learnings")
	}

	// Counters were written.
	recalled, _ := ledger.New(e.st).Get(ctx, "lifetime", "memories_recalled")
	if recalled <= 0 {
		t.Error("memories_recalled counter not incremented")
	}
}

func TestRecallMissIncrementsCounter(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(21_000_000)))
	ctx := context.Background()
	// Empty store + a query that matches nothing.
	set, err := e.Recall(ctx, RecallQuery{TaskHint: "nonexistent zzz", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	if len(res) != 0 {
		t.Fatalf("expected no results, got %d", len(res))
	}
	misses, _ := ledger.New(e.st).Get(ctx, "lifetime", "recall_misses")
	if misses != 1 {
		t.Errorf("recall_misses = %d, want 1", misses)
	}
}

// TestRecallExplicitKindIsAuthoritative: an explicit `kind` filter is now
// authoritative — pinned do_not_repeat are filtered like any other kind. This
// supersedes spec §9.2's filtered-recall behavior; pins keep their session-start
// tier and just-in-time anchored surfacing, so they are not lost. With NO kind
// filter the pin still surfaces.
func TestRecallExplicitKindIsAuthoritative(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(30_000_000)))
	ctx := context.Background()

	pinID, _, _, err := e.Record(ctx, NewMemory{Kind: KindDoNotRepeat,
		Body: "never disable the busy_timeout pragma on the store connection"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindBug,
		Body: "nil deref in the recall budgeter when scored is empty",
		Refs: []Ref{{Type: RefFile, Value: "internal/memory/recall.go"}}}); err != nil {
		t.Fatal(err)
	}

	// kind=bug → the do_not_repeat pin must NOT appear (filter is authoritative).
	set, err := e.Recall(ctx, RecallQuery{
		Kind:  KindBug,
		Files: []string{"internal/memory/recall.go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range set.Results {
		if r.Record.ID == pinID {
			t.Error("explicit kind filter must exclude a non-matching pinned do_not_repeat")
		}
	}

	// no kind filter → the pin still surfaces (§9.2 retained for unfiltered recall).
	set, err = e.Recall(ctx, RecallQuery{Files: []string{"internal/memory/recall.go"}})
	if err != nil {
		t.Fatal(err)
	}
	var sawPin bool
	for _, r := range set.Results {
		if r.Record.ID == pinID {
			sawPin = true
		}
	}
	if !sawPin {
		t.Error("unfiltered recall must still surface pinned do_not_repeat (§9.2)")
	}
}

// TestRecallLimitCapsReturned: `limit` caps the number of returned query-matched
// results — it is no longer just the lexical-candidate fetch size.
func TestRecallLimitCapsReturned(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(40_000_000)))
	ctx := context.Background()
	// Six DISTINCT-body learnings (distinct so MinHash dedup does not collapse
	// them) sharing one file ref. Structural candidates enter idset independent of
	// the lexical fetch size, so they reveal whether `limit` caps the *returned* set.
	bodies := []string{
		"alpha concurrency wal busy timeout immediate writer pool serialized mutex per connection",
		"bravo migration guarded user_version pragma idempotent first run lock serializes processes",
		"charlie recall structural lexical recency reinforcement branch budget greedy selection order",
		"delta synonym expansion identifier split camel snake kebab dotted token search text build",
		"echo minhash lsh band signature jaccard shingle near duplicate reinforce threshold confirm",
		"foxtrot embedding vector cosine ann index quantize recall candidate rerank distance metric",
	}
	for _, b := range bodies {
		if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning,
			Body: b,
			Refs: []Ref{{Type: RefFile, Value: "internal/limit/probe.go"}}}); err != nil {
			t.Fatal(err)
		}
	}
	set, err := e.Recall(ctx, RecallQuery{Files: []string{"internal/limit/probe.go"}, Limit: 3, TokenBudget: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Results) > 3 {
		t.Fatalf("limit=3 must cap returned results, got %d", len(set.Results))
	}
}

// TestRecallPinSubBudgetCapsPins: pinned do_not_repeat are bounded by a dedicated
// sub-budget (spec §9.2) — the top pin is always kept, but a pin-heavy branch can
// no longer flood an (unfiltered) recall with every pin.
func TestRecallPinSubBudgetCapsPins(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(41_000_000)))
	ctx := context.Background()
	bodies := []string{
		"never hardcode secrets in source files or config because rotation becomes impossible later",
		"never disable the busy_timeout pragma on the store connection or writers will fail under load",
		"never add a redundant toolchain directive to go.mod since it silently breaks reproducible builds",
		"never run migrations outside the user_version guard or concurrent processes will corrupt state",
		"never block the writer pool with a long running transaction that starves every other caller",
		"never skip the wal checkpoint on the shutdown path or the database file grows without bound",
	}
	for _, b := range bodies {
		if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindDoNotRepeat, Body: b}); err != nil {
			t.Fatal(err)
		}
	}
	// kind="" so pins flow; tiny budget so the pin sub-budget (budget/2) bites.
	set, err := e.Recall(ctx, RecallQuery{TaskHint: "busy_timeout pragma writers fail", TokenBudget: 40})
	if err != nil {
		t.Fatal(err)
	}
	var pinCount int
	for _, r := range set.Results {
		if r.Record.Kind == KindDoNotRepeat {
			pinCount++
		}
	}
	if pinCount == 0 {
		t.Fatal("at least the top-ranked pin must always surface")
	}
	if pinCount == len(bodies) {
		t.Fatalf("pin sub-budget must cap pins; all %d surfaced", pinCount)
	}
}

// TestRecallMissWhenBudgetExcludesAll guards I2: recall_misses must count a
// recall that found candidates but returned nothing because the budget excluded
// them — not only the empty-candidate case.
func TestRecallMissWhenBudgetExcludesAll(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(31_000_000)))
	ctx := context.Background()

	big := "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi"
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Body: big,
		Refs: []Ref{{Type: RefFile, Value: "internal/memory/recall.go"}}}); err != nil {
		t.Fatal(err)
	}

	set, err := e.Recall(ctx, RecallQuery{
		Files:       []string{"internal/memory/recall.go"},
		TokenBudget: 1, // far below the candidate's token cost
	})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	if len(res) != 0 {
		t.Fatalf("expected empty result under budget=1, got %d", len(res))
	}
	misses, _ := ledger.New(e.st).Get(ctx, "lifetime", "recall_misses")
	if misses != 1 {
		t.Errorf("recall_misses = %d, want 1 (candidate existed but budget excluded it)", misses)
	}
}

// TestRecallSynonymBridging locks in §9.3: a query using an abbreviation ("db")
// recalls a memory whose body used the full word ("database"), because write-
// time synonym expansion indexed both forms into search_text.
func TestRecallSynonymBridging(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(32_000_000)))
	ctx := context.Background()
	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning,
		Title: "pooling",
		Body:  "reuse the database connection pool instead of dialing per request"})
	if err != nil {
		t.Fatal(err)
	}
	set, err := e.Recall(ctx, RecallQuery{TaskHint: "db"})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	var found bool
	for _, r := range res {
		if r.Record.ID == id {
			found = true
		}
	}
	if !found {
		t.Error("query 'db' should recall a 'database' memory via synonym expansion")
	}
}

func TestBaselineRecallSurfacesCerebrumKinds(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(10_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()
	for _, nm := range []NewMemory{
		{Kind: KindPreference, Title: "pref", Body: "use tabs not spaces here", Branch: "main", Source: "cli"},
		{Kind: KindLearning, Title: "learn", Body: "store lives outside the worktree", Branch: "main", Source: "cli"},
		{Kind: KindDecision, Title: "decide", Body: "chose sqlite over flat files", Branch: "main", Source: "cli"},
	} {
		if _, _, _, err := e.Record(ctx, nm); err != nil {
			t.Fatal(err)
		}
	}
	set, err := e.Recall(ctx, RecallQuery{Branch: "main", Baseline: true, TokenBudget: 100000})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	got := map[Kind]bool{}
	for _, r := range res {
		got[r.Record.Kind] = true
	}
	for _, k := range []Kind{KindPreference, KindLearning, KindDecision} {
		if !got[k] {
			t.Errorf("baseline recall missing kind %s", k)
		}
	}
}

func TestBaselineRecallExcludesBug(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(10_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "keep", Body: "a durable learning fact", Branch: "main", Source: "cli"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindBug, Title: "boom", Body: "npe in the request handler", Branch: "main", Source: "cli"}); err != nil {
		t.Fatal(err)
	}
	set, err := e.Recall(ctx, RecallQuery{Branch: "main", Baseline: true, TokenBudget: 100000})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	for _, r := range res {
		if r.Record.Kind == KindBug {
			t.Errorf("baseline recall must exclude bug, got %q", r.Record.Title)
		}
	}
}

func TestBaselineRecallBranchVisible(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(10_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "global", Body: "alpha unique global one", Source: "cli"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "onbranch", Body: "beta unique feature two", Branch: "feature", Source: "cli"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "otherbranch", Body: "gamma unique main three", Branch: "main", Source: "cli"}); err != nil {
		t.Fatal(err)
	}
	set, err := e.Recall(ctx, RecallQuery{Branch: "feature", Baseline: true, TokenBudget: 100000})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	titles := map[string]bool{}
	for _, r := range res {
		titles[r.Record.Title] = true
	}
	if !titles["global"] || !titles["onbranch"] {
		t.Errorf("want global+onbranch visible on feature branch; got %v", titles)
	}
	if titles["otherbranch"] {
		t.Errorf("main-branch memory leaked onto feature branch")
	}
}

func TestBaselineRecallRespectsBudgetAndPinsFirst(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(10_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()
	pinID, _, _, err := e.Record(ctx, NewMemory{Kind: KindDoNotRepeat, Title: "never", Body: "never hardcode secrets in source", Branch: "main", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		body := fmt.Sprintf("decision number %d with a fairly long body to consume token budget quickly", i)
		if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision, Title: fmt.Sprintf("d%d", i), Body: body, Branch: "main", Source: "cli"}); err != nil {
			t.Fatal(err)
		}
	}
	set, err := e.Recall(ctx, RecallQuery{Branch: "main", Baseline: true, TokenBudget: 20})
	if err != nil {
		t.Fatal(err)
	}
	res := set.Results
	hasPin := false
	for _, r := range res {
		if r.Record.ID == pinID {
			hasPin = true
		}
	}
	if !hasPin {
		t.Errorf("pinned do_not_repeat must be included regardless of budget")
	}
	if len(res) > 3 {
		t.Errorf("budget not enforced: got %d results", len(res))
	}
}

func TestBaselineRecallIncludesOpenTodo(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(5_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	todoID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindTodo, Title: "finish the parser", Body: "finish the parser work", Branch: "main", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	doneID, _, _, _ := e.Record(ctx, NewMemory{
		Kind: KindTodo, Title: "already finished", Body: "already finished work", Branch: "main", Source: "cli",
	})
	if _, err := e.CompleteTodo(ctx, doneID); err != nil {
		t.Fatal(err)
	}

	set, err := e.Recall(ctx, RecallQuery{Branch: "main", Baseline: true, TokenBudget: 10000})
	if err != nil {
		t.Fatal(err)
	}
	results := set.Results
	var sawOpen, sawDone bool
	for _, r := range results {
		switch r.Record.ID {
		case todoID:
			sawOpen = true
		case doneID:
			sawDone = true
		}
	}
	if !sawOpen {
		t.Error("open todo missing from session-start baseline recall")
	}
	if sawDone {
		t.Error("done todo must not appear in baseline recall")
	}
}

func TestRecallStampsLastUsedEpoch(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(12_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	id, _, _, err := e.Record(ctx, NewMemory{
		Kind:   KindLearning,
		Title:  "store wal pragmas",
		Body:   "open applies wal and busy timeout pragmas on every connection",
		Refs:   []Ref{{Type: RefFile, Value: "internal/store/store.go"}},
		Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Pretend we are at epoch 7.
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		return setMetaInt(ctx, c, metaActivityEpoch, 7)
	}); err != nil {
		t.Fatal(err)
	}

	set, err := e.Recall(ctx, RecallQuery{
		Files:       []string{"internal/store/store.go"},
		Branch:      "main",
		TokenBudget: 100000,
	})
	res := set.Results
	if err != nil || len(res) == 0 {
		t.Fatalf("recall returned %d results, err=%v", len(res), err)
	}

	var epoch, count int64
	if err := e.st.DB.QueryRowContext(ctx,
		`SELECT last_used_epoch, recall_count FROM memories WHERE id=?`, id).
		Scan(&epoch, &count); err != nil {
		t.Fatal(err)
	}
	if epoch != 7 {
		t.Errorf("last_used_epoch = %d, want 7", epoch)
	}
	if count != 1 {
		t.Errorf("recall_count = %d, want 1", count)
	}
}

func TestRankedKeepsEveryPinAndStampsNothing(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(20_000_000)))
	ctx := context.Background()
	var pins []string
	for _, b := range []string{
		"never add a redundant toolchain directive to go.mod it breaks builds on older toolchains",
		"never call the indexer from a hook without the lock held or two writers race each other",
	} {
		id, _, _, err := e.Record(ctx, NewMemory{Kind: KindDoNotRepeat, Body: b})
		if err != nil {
			t.Fatal(err)
		}
		pins = append(pins, id)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Body: "wal mode needs a busy timeout on every connection"}); err != nil {
		t.Fatal(err)
	}
	got, err := e.Ranked(ctx, RecallQuery{Baseline: true, TokenBudget: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !slices.Contains(pins, got[0].Record.ID) || !slices.Contains(pins, got[1].Record.ID) || got[2].Record.Kind != KindLearning {
		t.Fatalf("ranked %+v, want both pins then the learning", got)
	}
	recalled := func() int64 {
		n, err := e.led.Get(ctx, "lifetime", "memories_recalled")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := recalled(); n != 0 {
		t.Fatalf("Ranked counted %d recalls", n)
	}
	e.NoteRecalled(ctx, got[:1])
	if n := recalled(); n != 1 {
		t.Fatalf("NoteRecalled counted %d recalls, want 1", n)
	}
}

func TestRecentBugsNegativeLimitReturnsAll(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(20_000_000)))
	ctx := context.Background()
	for i := range 7 {
		if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindBug, Title: fmt.Sprintf("bug %d", i), Body: fmt.Sprintf("distinct failure number %d in module %c", i, 'a'+i)}); err != nil {
			t.Fatal(err)
		}
	}
	bugs, err := e.RecentBugs(ctx, "", -1)
	if err != nil || len(bugs) != 7 {
		t.Fatalf("got %d bugs, %v; want 7", len(bugs), err)
	}
}

func TestTrustFactorRanking(t *testing.T) {
	if got := trustFactor(&Record{Kind: KindLearning}); got != 1.0 {
		t.Fatalf("neutral trustFactor = %v, want 1.0", got)
	}

	// Verified boost <= +20%.
	v1 := trustFactor(&Record{Kind: KindLearning, UpvoteCount: 1})
	v100 := trustFactor(&Record{Kind: KindLearning, UpvoteCount: 100})
	if v1 <= 1.0 || v100 > 1.200001 {
		t.Fatalf("verified boost out of bounds: v1=%v v100=%v", v1, v100)
	}

	// Noise penalty <= -15%, works even when RecallCount == 0.
	nFresh := trustFactor(&Record{Kind: KindLearning, NoiseCount: 3, RecallCount: 0})
	nMax := trustFactor(&Record{Kind: KindLearning, NoiseCount: 100, RecallCount: 0})
	if nFresh >= 1.0 || nMax < 0.849999 {
		t.Fatalf("noise penalty out of bounds: nFresh=%v nMax=%v", nFresh, nMax)
	}

	// Ignored-impression drag (-8%) applies to non-pinned learning/decision with recall_count >= 15 and upvote_count == 0,
	// and does NOT apply to preference, do_not_repeat, or pinned rows.
	dragLearn := trustFactor(&Record{Kind: KindLearning, RecallCount: 15})
	dragDec := trustFactor(&Record{Kind: KindDecision, RecallCount: 20})
	if dragLearn != 0.92 || dragDec != 0.92 {
		t.Fatalf("ignored drag = %v / %v, want 0.92", dragLearn, dragDec)
	}
	for _, exempt := range []*Record{
		{Kind: KindPreference, RecallCount: 20},
		{Kind: KindDoNotRepeat, RecallCount: 20},
		{Kind: KindLearning, Pinned: true, RecallCount: 20},
		{Kind: KindLearning, RecallCount: 20, UpvoteCount: 1},
	} {
		if got := trustFactor(exempt); got < 1.0 {
			t.Fatalf("exempt record %+v got penalized: %v", exempt, got)
		}
	}

	// Active dispute multiplies by 0.35.
	disp := trustFactor(&Record{Kind: KindLearning, ActiveDisputeCount: 1})
	if disp != 0.35 {
		t.Fatalf("dispute factor = %v, want 0.35", disp)
	}
}

func TestBaselineDefersAnchoredLearnings(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()

	record := func(nm NewMemory) string {
		t.Helper()
		id, _, _, err := e.Record(ctx, nm)
		if err != nil {
			t.Fatalf("Record(%q): %v", nm.Title, err)
		}
		return id
	}

	// Deferred: non-pinned file-anchored and symbol-anchored learnings.
	deferredFile := record(NewMemory{
		Kind: KindLearning, Title: "deferred file learning", Body: "file specific detail xq1",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	deferredSym := record(NewMemory{
		Kind: KindLearning, Title: "deferred symbol learning", Body: "symbol specific detail xq2",
		Refs: []Ref{{Type: RefSymbol, Value: "Helper"}},
	})

	// Kept: pinned file-anchored learning, unanchored learning, tag-only learning,
	// preference, do_not_repeat, anchored decision, and open todo.
	keptPinned := record(NewMemory{
		Kind: KindLearning, Title: "pinned learning", Body: "important pinned learning xq3", Pinned: true,
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	keptUnanchored := record(NewMemory{
		Kind: KindLearning, Title: "unanchored learning", Body: "repo wide learning xq4",
	})
	keptTagOnly := record(NewMemory{
		Kind: KindLearning, Title: "tag-only learning", Body: "tagged learning xq5",
		Refs: []Ref{{Type: RefTag, Value: "perf"}},
	})
	keptPref := record(NewMemory{
		Kind: KindPreference, Title: "pref", Body: "style preference xq6",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	keptDNR := record(NewMemory{
		Kind: KindDoNotRepeat, Title: "dnr", Body: "never do this xq7",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	keptDec := record(NewMemory{
		Kind: KindDecision, Title: "decision", Body: "settled architecture xq8",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	keptTodo := record(NewMemory{
		Kind: KindTodo, Title: "todo", Body: "open work item xq9",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})

	set, err := e.Recall(ctx, RecallQuery{Baseline: true, TokenBudget: 4000})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range set.Results {
		got[r.Record.ID] = true
	}
	for _, id := range []string{deferredFile, deferredSym} {
		if got[id] {
			t.Errorf("baseline recall unexpectedly included deferred anchored learning %s", id)
		}
	}
	for _, id := range []string{keptPinned, keptUnanchored, keptTagOnly, keptPref, keptDNR, keptDec, keptTodo} {
		if !got[id] {
			t.Errorf("baseline recall omitted %s", id)
		}
	}

	// Non-baseline recall still surfaces the deferred anchored learnings.
	qSet, err := e.Recall(ctx, RecallQuery{TaskHint: "file specific detail xq1", Files: []string{"a.go"}, TokenBudget: 4000})
	if err != nil {
		t.Fatal(err)
	}
	foundDeferred := false
	for _, r := range qSet.Results {
		if r.Record.ID == deferredFile {
			foundDeferred = true
		}
	}
	if !foundDeferred {
		t.Errorf("non-baseline recall did not find deferred file-anchored learning")
	}
}
