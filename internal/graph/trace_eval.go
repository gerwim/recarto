//go:build retrieval_eval

package graph

import "context"

type traceKey struct{}

// SearchTrace snapshots node order before the next stage mutates the same
// candidates. A missing stage was skipped. An empty slice means no hits.
type SearchTrace struct {
	Words   []string
	Explain bool
	Stages  map[string][]string
}

func (t *SearchTrace) Context(ctx context.Context) context.Context {
	t.Stages = make(map[string][]string)
	return context.WithValue(ctx, traceKey{}, t)
}

func traceSearch(ctx context.Context, stage string, hits any) {
	t, _ := ctx.Value(traceKey{}).(*SearchTrace)
	if t == nil {
		return
	}
	ids := []string{}
	switch rows := hits.(type) {
	case conceptQuery:
		t.Words, t.Explain = rows.words, rows.explain
		return
	case []conceptHit:
		for i := range rows {
			ids = append(ids, rows[i].result.NodeID)
		}
	case []*conceptHit:
		for _, h := range rows {
			ids = append(ids, h.result.NodeID)
		}
	case []SearchResult:
		for _, h := range rows {
			ids = append(ids, h.NodeID)
		}
	case []linkedOperation:
		for i := range rows {
			ids = append(ids, rows[i].result.NodeID)
		}
	case []passage:
		for i := range rows {
			ids = append(ids, rows[i].hit.result.NodeID)
		}
	case *conceptHit:
		// Source spans are evaluated one at a time, in file scan order.
		ids = append(t.Stages[stage], rows.result.NodeID)
	default:
		panic("unknown search trace stage")
	}
	t.Stages[stage] = ids
}

// EvaluationDeclarations reads the same versioned handles as named lookup.
// Only called after the production query finishes.
func (e *Engine) EvaluationDeclarations(ctx context.Context, wt string, paths []string) ([]SearchResult, error) {
	return e.declarationMatches(ctx, wt, nameLookup{files: paths})
}
