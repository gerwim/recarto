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

// Each positive row pairs one short project memory with a task an agent
// might actually receive. A dash in both memory fields marks a question
// about a feature absent from the fixture.
func memoryTaskFixture(t *testing.T) (*app.App, []memoryTaskCase) {
	t.Helper()
	t.Setenv("RECARTO_RECALL_FLOOR", "1")
	t.Setenv("RECARTO_SEMANTIC", "1")
	a := newTestApp(t, "main")
	ctx := t.Context()
	a.Git.Worktree = t.TempDir()
	indexBudgetFile(t, a, "package fixture\n")
	f, err := os.Open("testdata/agent_memory.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r := csv.NewReader(f)
	r.Comma = '\t'
	r.FieldsPerRecord = 3
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 || rows[0][0] != "title" || rows[0][2] != "task" {
		t.Fatal("invalid memory fixture header")
	}
	rows = rows[1:]
	cases := make([]memoryTaskCase, len(rows))
	for i, row := range rows {
		cases[i] = memoryTaskCase{task: row[2], title: row[0]}
		if row[0] == "-" {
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

func TestTaskMemoryRetrieval(t *testing.T) {
	a, cases := memoryTaskFixture(t)
	t.Run("short", func(t *testing.T) { evaluateTaskMemories(t, a, cases) })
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
		evaluateTaskMemories(t, a, cases)
	})
}

func evaluateTaskMemories(t *testing.T, a *app.App, cases []memoryTaskCase) {
	var first, found, positive, empty, negative, tokens, notes int
	for _, q := range cases {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: q.task})
		if err != nil {
			t.Fatalf("task %q: %v", q.task, err)
		}
		checkBudget(t, out, out.BudgetUsed, 550)
		tokens += out.BudgetUsed
		notes += len(out.Memories)
		if q.id == "" {
			negative++
			if len(out.Memories) == 0 {
				empty++
			} else {
				t.Logf("unexpected result for %q: %q", q.task, out.Memories[0].Title)
			}
			continue
		}
		positive++
		rank := 0
		for j, m := range out.Memories {
			if m.ID == q.id {
				rank = j + 1
				break
			}
		}
		if rank == 1 {
			first++
		}
		if rank > 0 {
			found++
		}
		if rank != 1 {
			t.Logf("rank %d for %q (wanted %q)", rank, q.task, q.title)
		}
	}
	t.Logf("first %d/%d, returned %d/%d, absent %d/%d, total notes %d, estimated tokens %d",
		first, positive, found, positive, empty, negative, notes, tokens)
	if positive != 36 || negative != 20 {
		t.Fatalf("incomplete evaluation: got %d positive and %d negative queries", positive, negative)
	}
	if first < 24 || found < 26 || empty < 19 || notes > 45 {
		t.Error("task memory retrieval fell below the baseline")
	}
}

// Reuse questions from unrelated library searches to detect over-eager
// suggestions. A few have genuine topic overlap, so this measures how
// often context is offered, without labelling each hit incorrect.
func TestTaskMemoryLibraryControls(t *testing.T) {
	a, _ := memoryTaskFixture(t)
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
