package mcp

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/embedding/minilm"
	"github.com/gerwim/recarto/internal/memory"
)

// Reuse the sanitized recall corpus, including its original pins,
// references and trust signals. An empty code checkout isolates the
// question and the returned note from structural matches.
func TestTaskMemoryExcerpts(t *testing.T) {
	t.Setenv("RECARTO_RECALL_FLOOR", "1")
	t.Setenv("RECARTO_SEMANTIC", "1")
	a := newTestApp(t, "master")
	// Match the source fixture's evaluation time, after the last import.
	clk := a.Clock.(*clock.Fake)
	clk.Advance(time.UnixMilli(1_790_000_000_000).Sub(clk.Now()))
	a.Git.Worktree = t.TempDir()
	indexBudgetFile(t, a, "package fixture\n")
	data, err := os.ReadFile("../memory/testdata/recall_eval.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Memories []struct {
			memory.ImportMemory
			Created    int64 `json:"created_at"`
			Reinforced int   `json:"reinforcement_count"`
		}
		Unrelated []string
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{}
	for _, row := range fixture.Memories {
		m := row.ImportMemory
		m.CreatedAt, m.ReinforcementCount, m.Source = row.Created, row.Reinforced, "recall-eval"
		outcome, id, err := a.Engine.ImportMemory(t.Context(), m)
		if err != nil || outcome != memory.ImportInserted || id != m.ID {
			t.Fatalf("import %s: %v %v", m.ID, outcome, err)
		}
		bodies[m.ID] = m.Body
	}

	if len(fixture.Unrelated) != 47 || len(bodies) != 73 {
		t.Fatal("incomplete memory passage evaluation")
	}
	for _, tc := range []struct {
		file      string
		count     int
		unrelated []string
	}{{"agent_excerpt.tsv", 40, fixture.Unrelated}, {"agent_excerpt_transfer.tsv", 33, nil}} {
		t.Run(tc.file, func(t *testing.T) {
			rows := memoryTaskRows(t, tc.file, [3]string{"task", "id", "fact"})
			if len(rows) != tc.count {
				t.Fatalf("got %d questions, want %d", len(rows), tc.count)
			}

			evaluateMemoryExcerpts(t, a, rows, bodies, tc.unrelated)
		})
	}
}

func evaluateMemoryExcerpts(t *testing.T, a *app.App, rows [][]string, bodies map[string]string, unrelated []string) {
	t.Helper()
	ask := func(task string) TaskContextOutput {
		t.Helper()
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: "auto_v1"})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, 550)
		return out
	}
	// Check a specific passage in a specific note. Other notes may
	// also answer the question. Count only the labelled evidence.
	var possible, visible, first, found, notes, tokens, empty int
	for _, row := range rows {
		task, id, fact := row[0], row[1], row[2]
		body := bodies[id]
		// Each note is the target of exactly one question across both sets.
		delete(bodies, id)
		if fact == "" || !strings.Contains(body, fact) {
			t.Fatalf("missing passage in %s", id)
		}
		request := planTask(TaskContextInput{Task: task}, true)
		if strings.Contains(request.noteExcerpt(body), fact) {
			possible++
		}
		out := ask(task)
		notes += len(out.Memories)
		tokens += out.BudgetUsed
		for i, item := range out.Memories {
			if item.ID == id {
				if i == 0 {
					first++
				}
				found++
				if strings.Contains(item.Excerpt, fact) {
					visible++
				}
				break
			}
		}
	}
	for _, task := range unrelated {
		out := ask(task)
		if len(out.Memories) == 0 {
			empty++
		}
		notes += len(out.Memories)
		tokens += out.BudgetUsed
	}
	t.Logf("%d tasks, target first %d, returned %d, passage if selected %d, shown %d, notes %d, estimated tokens %d", len(rows), first, found, possible, visible, notes, tokens)
	if len(unrelated) == 0 {
		if minilm.Default() != nil && (visible < 9 || found < 18) {
			t.Errorf("held-back evidence regressed: shown %d, notes found %d", visible, found)
		}
		return
	}
	t.Logf("unrelated empty %d/%d", empty, len(unrelated))
	// Separate passage selection from ranking. A missing note can
	// hide an improvement or regression in the displayed evidence.
	if possible < 25 {
		t.Errorf("only %d of 40 target excerpts contain the fact", possible)
	}
	if minilm.Default() != nil && (visible < 21 || found < 29 || empty < 38) {
		t.Errorf("memory evidence regressed: shown %d, notes found %d, unrelated empty %d", visible, found, empty)
	}
}
