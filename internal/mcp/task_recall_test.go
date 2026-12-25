package mcp

import (
	"encoding/csv"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/memory"
)

type memoryTaskCase struct {
	task, title, id string
}

func memoryTaskRows(t *testing.T, file string, columns [3]string) [][]string {
	t.Helper()
	f, err := os.Open("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma = '\t'
	r.FieldsPerRecord = len(columns)
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 || [3]string(rows[0]) != columns {
		t.Fatal("invalid memory fixture header")
	}
	return rows[1:]
}

// Each positive row pairs one short project memory with an agent task.
// A dash marks an unrelated question. A question mark asks for a detail
// not recorded about a topic that is present in the collection.
func memoryTaskFixture(t *testing.T, file string) (*app.App, []memoryTaskCase) {
	t.Helper()
	return memoryTasksInMode(t, file, "1")
}

func memoryTasksInMode(t *testing.T, file, mode string) (*app.App, []memoryTaskCase) {
	t.Helper()
	t.Setenv("RECARTO_RECALL_FLOOR", "1")
	t.Setenv("RECARTO_SEMANTIC", mode)
	a := newTestApp(t, "main")
	ctx := t.Context()
	a.Git.Worktree = t.TempDir()
	indexBudgetFile(t, a, "package fixture\n")
	rows := memoryTaskRows(t, file, [3]string{"title", "body", "task"})
	cases := make([]memoryTaskCase, len(rows))
	for i, row := range rows {
		cases[i] = memoryTaskCase{task: row[2], title: row[0]}
		if row[0] == "-" || row[0] == "?" {
			if row[1] != row[0] {
				t.Fatalf("invalid control row %d", i+2)
			}
			continue
		}
		id := fmt.Sprintf("019ea328-7703-7ace-a586-%012d", i)
		outcome, got, err := a.Engine.ImportMemory(ctx, memory.ImportMemory{
			ID: id, Kind: memory.KindLearning, Title: row[0], Body: row[1],
			CreatedAt: 1_700_000_000_000, Confidence: 1,
		})
		if err != nil || outcome != memory.ImportInserted || got != id {
			t.Fatalf("import %q: %v, %v", row[0], outcome, err)
		}
		cases[i].id = id
	}
	return a, cases
}

// Supplying the title models a caller that knows the subject of a
// decision but uses an ordinary question around it. This is a separate
// check from paraphrase retrieval with the local models enabled.
func TestTaskMemoryKeywordQuestions(t *testing.T) {
	for _, file := range []string{
		"agent_memory.tsv", "agent_memory_transfer.tsv",
		"agent_memory_implementations.tsv", "agent_memory_neighbors.tsv",
	} {
		t.Run(file, func(t *testing.T) {
			a, cases := memoryTasksInMode(t, file, "0")
			for i := range cases {
				if cases[i].id != "" {
					cases[i].task = "What did we decide about " + strings.ToLower(cases[i].title) + "?"
				}
			}
			got := evaluateTaskMemories(t, a, cases)
			if got.positive == 0 || got.first != got.positive || got.empty != got.negative {
				t.Errorf("keyword question results: %+v", got)
			}
		})
	}
}

func TestTaskMemoryRetrieval(t *testing.T) {
	a, cases := memoryTaskFixture(t, "agent_memory.tsv")
	check := func(t *testing.T) {
		t.Helper()
		got := evaluateTaskMemories(t, a, cases)
		if got.positive != 36 || got.negative != 20 || got.first < 24 || got.found < 26 || got.empty < 19 || got.notes > 45 {
			t.Errorf("task memory retrieval fell below the baseline: %+v", got)
		}
	}
	t.Run("short", check)
	t.Run("with instructions", func(t *testing.T) {
		data, err := os.ReadFile("testdata/agent_requests.txt")
		if err != nil {
			t.Fatal(err)
		}
		forms := strings.Split(strings.TrimSpace(string(data)), "\n")
		for i := range cases {
			form := strings.TrimSpace(forms[i%len(forms)])
			if strings.Count(form, "{task}") != 1 {
				t.Fatalf("invalid task template %q", form)
			}
			cases[i].task = strings.Replace(form, "{task}", cases[i].task, 1)
		}
		check(t)
	})
}

func TestTaskMemoryTransfer(t *testing.T) {
	a, cases := memoryTaskFixture(t, "agent_memory_transfer.tsv")
	got := evaluateTaskMemories(t, a, cases)
	if got.positive != 40 || got.negative != 20 || got.nearby != 20 || got.first < 18 || got.found < 20 || got.empty < 19 || got.withheld < 15 {
		t.Errorf("short-note transfer quality fell below the baseline: %+v", got)
	}
}

// Each pair covers one recorded fact from a pinned public implementation
// and one question on the same topic outside the note's scope. A nearby
// suggestion can be useful but cannot establish the missing detail.
func TestTaskMemoryImplementationPairs(t *testing.T) {
	a, cases := memoryTaskFixture(t, "agent_memory_implementations.tsv")
	got := evaluateTaskMemories(t, a, cases)
	if got.positive != 28 || got.nearby != 28 || got.first < 23 || got.found != got.positive || got.withheld < 18 {
		t.Errorf("implementation note quality regressed: %+v", got)
	}
}

// These synthetic teams record a policy or an incident, then ask for
// that fact and a different detail about the same topic. Measure nearby
// suggestions separately from answers supported by a recorded note.
func TestTaskMemoryNeighbors(t *testing.T) {
	a, cases := memoryTaskFixture(t, "agent_memory_neighbors.tsv")
	got := evaluateTaskMemories(t, a, cases)
	if got.positive != 24 || got.nearby != 24 || got.found != got.positive || got.withheld < 11 {
		t.Fatalf("policy note quality regressed: %+v", got)
	}
}

// Short answers may give a value without naming the field. A duration
// can end at an event, a limit can be absent, and a count can be relative.
func TestTaskMemoryDetail(t *testing.T) {
	a, cases := memoryTaskFixture(t, "agent_memory_detail.tsv")
	got := evaluateTaskMemories(t, a, cases)
	if got.positive != 20 || got.nearby != 20 || got.found != got.positive || got.withheld < 8 {
		t.Fatalf("detail note quality regressed: %+v", got)
	}
}

// These are regression checks after the first independent run. The two
// fixtures mix implicit field values and closely related technical notes.
func TestTaskMemoryMorePairs(t *testing.T) {
	for _, tc := range []struct {
		file               string
		pairs, hits, empty int
	}{
		{"agent_memory_fields.tsv", 24, 24, 11},
		{"agent_memory_technical.tsv", 20, 19, 9},
	} {
		t.Run(tc.file, func(t *testing.T) {
			a, cases := memoryTaskFixture(t, tc.file)
			got := evaluateTaskMemories(t, a, cases)
			if got.positive != tc.pairs || got.nearby != tc.pairs || got.found < tc.hits || got.withheld < tc.empty {
				t.Errorf("paired task memory quality regressed: %+v", got)
			}
		})
	}
}

type memoryTaskCounts struct {
	first, found, positive int
	empty, negative        int
	nearby, withheld       int
	tokens, notes          int
}

func evaluateTaskMemories(t *testing.T, a *app.App, cases []memoryTaskCase) memoryTaskCounts {
	t.Helper()
	var m memoryTaskCounts
	for _, q := range cases {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: q.task})
		if err != nil {
			t.Fatalf("task %q: %v", q.task, err)
		}
		checkBudget(t, out, out.BudgetUsed, 550)
		m.tokens += out.BudgetUsed
		m.notes += len(out.Memories)
		if q.title == "?" {
			m.nearby++
			if len(out.Memories) == 0 {
				m.withheld++
			}
			continue
		}
		if q.id == "" {
			m.negative++
			if len(out.Memories) == 0 {
				m.empty++
			} else {
				t.Logf("unexpected result for %q: %q", q.task, out.Memories[0].Title)
			}
			continue
		}
		m.positive++
		rank := 0
		for j, item := range out.Memories {
			if item.ID == q.id {
				rank = j + 1
				break
			}
		}
		if rank == 1 {
			m.first++
		}
		if rank > 0 {
			m.found++
		}
		if rank != 1 {
			t.Logf("rank %d for %q (wanted %q)", rank, q.task, q.title)
		}
	}
	t.Logf("first %d/%d, returned %d/%d, total notes %d, estimated tokens %d",
		m.first, m.positive, m.found, m.positive, m.notes, m.tokens)
	if m.negative > 0 {
		t.Logf("unrelated empty %d/%d", m.empty, m.negative)
	}
	if m.nearby > 0 {
		t.Logf("nearby questions without a suggestion: %d/%d", m.withheld, m.nearby)
	}
	return m
}

// Reuse questions from unrelated library searches to detect over-eager
// suggestions. A few have genuine topic overlap, so this measures how
// often context is offered, without labelling each hit incorrect.
func TestTaskMemoryLibraryControls(t *testing.T) {
	a, _ := memoryTaskFixture(t, "agent_memory.tsv")
	var offers, total int
	for _, lang := range []string{"go", "python"} {
		data, err := os.ReadFile("testdata/library_controls_" + lang + ".tsv")
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			category, rest, _ := strings.Cut(line, "\t")
			if category != "prose" && category != "absent" {
				continue
			}
			task, _, _ := strings.Cut(rest, "\t")
			out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task})
			if err != nil {
				t.Fatal(err)
			}
			total++
			if len(out.Memories) > 0 {
				offers++
			}
		}
	}
	t.Logf("offered memory on %d/%d library questions", offers, total)
	if total != 76 || offers > 10 {
		t.Errorf("unexpected library control result: %d/%d", offers, total)
	}
}

func TestTaskMemoryEvidence(t *testing.T) {
	// Exact structural anchors survive even with weak wording. A global
	// pin and a weak paraphrase should not crowd out the strong match.
	ranked := []scopedResult{}
	for i, s := range []map[string]float64{
		{"lexical": 0, "semantic": 0},
		{"lexical": .4, "semantic": .55},
		{"lexical": .2, "semantic": .6},
		{"lexical": .2, "semantic": .3},
		{"structural": .1},
	} {
		ranked = append(ranked, scopedResult{RecallResult: memory.RecallResult{
			Record: &memory.Record{ID: fmt.Sprint(i), Pinned: i == 0}, Signals: s,
		}})
	}
	got := focusTaskMemories(ranked)
	if len(got) != 3 || got[0].Record.ID != "1" || got[1].Record.ID != "2" || got[2].Record.ID != "4" {
		t.Fatalf("unexpected focused results: %+v", got)
	}
}

func TestTaskMemoryIndependentDetail(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	t.Setenv("RECARTO_RECALL_FLOOR", "1")
	e := newTestApp(t, "main").Engine
	other := newTestApp(t, "other").Engine
	const question = "What happens to cached images when a user changes their password?"
	for _, tc := range []struct {
		name   string
		modify func(*scopedResult)
	}{
		{"complementary", nil},
		{"different repository", func(r *scopedResult) { r.engine = other }},
		{"different scope", func(r *scopedResult) { r.scope = scopeWorkspace }},
		{"different branch", func(r *scopedResult) { r.Record.Branch = "elsewhere" }},
		{"disputed", func(r *scopedResult) { r.Record.ActiveDisputeCount = 1 }},
		{"pinned", func(r *scopedResult) { r.Record.Pinned = true }},
		{"too weak", func(r *scopedResult) { r.Signals["semantic"] = .1 }},
		{"same information", func(r *scopedResult) {
			r.Record.Title = "Cached images"
			r.Record.Body = "Keep cached images in a private folder."
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			note := func(title, body string, score float64) scopedResult {
				return scopedResult{engine: e, RecallResult: memory.RecallResult{
					Record:  &memory.Record{Kind: memory.KindLearning, Title: title, Body: body},
					Signals: map[string]float64{"semantic": score},
				}}
			}
			first := note("Cached images", "Keep cached images in a private folder.", .6)
			second := note("Password changes", "When a user changes their password, purge all local data.", .36)
			want := 2
			if tc.modify != nil {
				tc.modify(&second)
				want = 1
			}
			got := focusTaskQuestion([]scopedResult{first, second}, question)
			if len(got) != want || got[0].Record != first.Record {
				t.Errorf("got %d notes, want %d with the original match first", len(got), want)
			}
		})
	}
}

func TestInferredNamesDoNotExpandTaskText(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	indexBudgetFile(t, a, `package app
// Encrypt the invoice before sending.
func ArchiveCustomerContactPreferences() {}
`)
	if _, err := recordMemory(t.Context(), a, RecordMemoryInput{Kind: "learning", Title: "Contact preferences", Body: "Archive customer contact preferences on a separate server"}); err != nil {
		t.Fatal(err)
	}
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "encrypt invoice"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Symbols) != 1 || out.Symbols[0].Symbol != "ArchiveCustomerContactPreferences" {
		t.Fatalf("missing code match: %+v", out.Symbols)
	}
	if len(out.Memories) != 0 {
		t.Errorf("expanded inferred name into unrelated text: %+v", out.Memories)
	}
}
