//go:build retrieval_eval

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/retrieval"
)

// TestTransferTrace is an offline driver for the pinned, single-repo
// questions. The test binary runs in an isolated indexed checkout. Labels
// are used only for scoring and the distinct counterfactual pool.
func TestTransferTrace(t *testing.T) {
	if os.Getenv("RECARTO_EVAL_TRANSFER") != "1" {
		t.Skip("run via the transfer diagnostic")
	}
	var cases []struct {
		Question string
		Targets  map[string]string // indexed node ID to accepted file
	}
	if err := json.NewDecoder(os.Stdin).Decode(&cases); err != nil {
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
	ctx := t.Context()
	for _, tc := range cases {
		in := TaskContextInput{Task: tc.Question, Evidence: "auto_v1", TokenBudget: 550}
		request := planTask(in, true)
		rs, err := request.contextRepos(ctx, a)
		if err != nil || len(rs) != 1 || rs[0].fresh.State != graph.Fresh {
			t.Fatalf("expected one fresh index: %v", err)
		}
		var trace graph.SearchTrace
		out, err := GetTaskContext(trace.Context(ctx), a, in)
		if err != nil {
			t.Fatal(err)
		}
		// Recreate the initial pool, even when auto chose locations only.
		in.Task = request.code
		matches, err := taskMatches(ctx, rs, in, request.clues)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		if len(matches) > 0 && matches[0].source == namedTask {
			names = request.clues.Names
		}
		query := retrieval.Interpret(request.code, names)
		limit := taskSymbolLimit
		if len(matches) > 0 && matches[0].source == rankedTask && query.HasNumber() {
			limit++
		}
		pool := passageSeeds(matches[:min(limit, len(matches))])
		pool.expand(ctx, callsOrMembers, request.clues, query.Residual())
		if err := pool.read(ctx); err != nil {
			t.Fatal(err)
		}
		record := map[string]any{
			"Trace": trace, "Scope": request.clues, "Reply": out,
			"Adaptive": passageRequest(matches, request.clues) && request.needsSource(matches[0]),
			"Pool":     priceOptions(ctx, a, query, pool),
		}
		var paths []string
		for _, path := range tc.Targets {
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
		rc := rs[0].rc
		declarations, err := rc.Graph.EvaluationDeclarations(ctx, rc.Git.Worktree, paths)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range declarations {
			if _, ok := tc.Targets[h.NodeID]; ok && !slices.ContainsFunc(pool.matches, func(m taskMatch) bool { return m.hit.NodeID == h.NodeID }) {
				pool.add(taskMatch{repo: rs[0], hit: h}, retrieval.Ranked)
			}
		}
		if err := pool.read(ctx); err != nil {
			t.Fatal(err)
		}
		record["Supplied"] = priceOptions(ctx, a, query, pool)
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("TRACE\t%s\n", data)
	}
}

type evalWindow struct {
	Path              string
	Start, End, Bytes int
}

type evalPool struct {
	Nodes         []string
	Read          []bool
	Partial       bool
	Default, Fits map[int][]evalWindow
}

// Inspect every representation priced by Select, before its ranking
// constraints. The transfer rubric accepts one complete span per alternative,
// so a second passage cannot make an unaffordable span cheaper.
func priceOptions(ctx context.Context, a *app.App, q retrieval.Query, pool passagePool) evalPool {
	symbols, _ := taskLocations(ctx, a, pool.matches)
	return priceView(passageView{pool: pool, symbols: symbols, query: q})
}

func priceView(v passageView) evalPool {
	pool, symbols, q := v.pool, v.symbols, v.query
	result := evalPool{Partial: pool.partial, Default: map[int][]evalWindow{}, Fits: map[int][]evalWindow{}}
	for i, m := range pool.matches {
		result.Nodes = append(result.Nodes, m.hit.NodeID)
		result.Read = append(result.Read, pool.sources[i].Definition.Text != "")
	}
	for _, budget := range []int{256, 550, 1000} {
		capacity := TaskContextOutput{}.passageCapacity(budget)
		window := func(p retrieval.Passage) evalWindow {
			return evalWindow{symbols[p.Index].Path, p.StartLine, p.EndLine, v.cost(p)}
		}
		chosen := retrieval.Select(q, pool.sources, capacity, func(p retrieval.Passage) int {
			w := window(p)
			if w.Bytes <= capacity {
				result.Fits[budget] = append(result.Fits[budget], w)
			}
			return w.Bytes
		})
		for _, p := range chosen {
			result.Default[budget] = append(result.Default[budget], window(p))
		}
	}
	return result
}

func TestTransferPriceOptionsIncludesEnvelope(t *testing.T) {
	var pool passagePool
	pool.add(taskMatch{hit: graph.SearchResult{NodeID: "first"}}, retrieval.Ranked)
	pool.add(taskMatch{hit: graph.SearchResult{NodeID: "second"}}, retrieval.Ranked)
	for i := range pool.sources {
		pool.sources[i].Definition = graph.SourceDefinition{Text: strings.Repeat("x", 700), StartLine: 1}
	}
	q := retrieval.Interpret("Where does the scheduler move expired work?", nil)
	view := passageView{pool: pool, query: q, symbols: []TaskSymbol{
		{Path: "short.go"}, {Path: strings.Repeat("long/", 80) + "file.go"},
	}}
	got := priceView(view)
	if len(got.Fits[256]) != 1 || len(got.Fits[550]) != 2 || len(got.Default[550]) != 1 {
		t.Fatalf("expected the metadata to exclude only the long path at 256: %+v", got)
	}
}
