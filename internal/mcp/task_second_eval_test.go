//go:build retrieval_eval

package mcp

import (
	"encoding/json"
	"fmt"
	"math/bits"
	"os"
	"slices"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/retrieval"
)

// Run in a copy of a pinned single-worktree store. Only the questions
// enter this process. The grader sees every fitting alternative as well
// as the two selected without labels.
func TestSecondExcerpt(t *testing.T) {
	if os.Getenv("RECARTO_EVAL_EXCERPTS") != "1" {
		t.Skip("run via the second excerpt comparison")
	}
	var questions []string
	if err := json.NewDecoder(os.Stdin).Decode(&questions); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.Open(app.Config{CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	for _, question := range questions {
		in := TaskContextInput{Task: question, Evidence: "auto_v1", TokenBudget: 550}
		out, err := GetTaskContext(t.Context(), a, in)
		if err != nil {
			t.Fatal(err)
		}
		record := secondExcerpts(t, a, in, out)
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("EXCERPTS\t%s\n", data)
	}
}

type excerptComparison struct {
	Initial, First, Terms string
	Options               []TaskSymbol
}

type excerptChoice struct {
	newTerms, total, rank, cost int
}

func (c excerptChoice) better(other excerptChoice) bool {
	if c.newTerms != other.newTerms {
		return c.newTerms > other.newTerms
	}
	if c.total != other.total {
		return c.total > other.total
	}
	if c.rank != other.rank {
		return c.rank < other.rank
	}
	return c.cost < other.cost
}

func secondExcerpts(t *testing.T, a *app.App, in TaskContextInput, out TaskContextOutput) excerptComparison {
	t.Helper()
	initial, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	result := excerptComparison{Initial: string(initial), First: string(initial), Terms: string(initial)}
	request := planTask(in, true)
	ctx := t.Context()
	rs, err := request.contextRepos(ctx, a)
	if err != nil || len(rs) != 1 || rs[0].fresh.State != graph.Fresh {
		t.Fatalf("expected one fresh store: %v", err)
	}
	clues := request.clues
	if len(out.Symbols) < 2 || len(out.Memories) != 0 || request.history || clues.Definition || len(clues.Names)+len(clues.Files) != 0 {
		return result
	}
	var source string
	for _, row := range out.Symbols {
		if row.Snippet != "" || row.Excerpt != "" {
			if source != "" {
				return result
			}
			source = row.Symbol + "\n" + row.Snippet + row.Excerpt
		}
	}
	if source == "" {
		return result
	}
	in.Task = request.code
	matches, err := taskMatches(ctx, rs, in, clues)
	if err != nil {
		t.Fatal(err)
	}
	if !passageRequest(matches, clues) || matches[0].source != rankedTask || !request.needsSource(matches[0]) {
		return result
	}
	query := retrieval.Interpret(request.code, nil)
	limit := taskSymbolLimit
	if query.HasNumber() {
		limit++
	}
	pool := passageSeeds(matches[:min(limit, len(matches))])
	pool.expand(ctx, callsOrMembers, clues, query.Residual())
	symbols, _ := taskLocations(ctx, a, pool.matches)
	if err := pool.read(ctx); err != nil {
		t.Fatal(err)
	}
	v := passageView{pool: pool, symbols: symbols, query: query}
	result.compare(t, v, out, query.EvaluationTerms(source), in.TokenBudget)
	return result
}

func (r *excerptComparison) compare(t *testing.T, v passageView, out TaskContextOutput, seen uint32, budget int) {
	t.Helper()
	first, terms := excerptChoice{rank: len(out.Symbols)}, excerptChoice{}
	retrieval.Select(v.query, v.pool.sources, (TaskContextOutput{}).passageCapacity(budget), func(p retrieval.Passage) int {
		cost := v.cost(p)
		location, m := v.symbols[p.Index], v.pool.matches[p.Index]
		i := slices.Index(out.Symbols, location)
		if i == -1 || m.hit.IsTest() || m.ambiguous || slices.Index(v.symbols[p.Index+1:], location) >= 0 ||
			slices.Index(v.symbols[:p.Index], location) >= 0 {
			return cost
		}
		candidate := out
		candidate.Symbols = slices.Clone(out.Symbols)
		row := passageRow(location, m.hit, p)
		candidate.Symbols[i] = row
		if measureBudget(&candidate, &candidate.BudgetUsed) > budget {
			return cost
		}
		r.Options = append(r.Options, row)
		encoded, err := json.Marshal(candidate)
		if err != nil {
			t.Fatal(err)
		}
		choice := excerptChoice{rank: i, cost: len(encoded)}
		if choice.better(first) {
			first, r.First = choice, string(encoded)
		}
		words := v.query.EvaluationTerms(p.Text)
		choice.total = bits.OnesCount32(words)
		choice.newTerms = bits.OnesCount32(words &^ seen)
		if choice.newTerms > 0 && choice.better(terms) {
			terms, r.Terms = choice, string(encoded)
		}
		return cost
	})
}
