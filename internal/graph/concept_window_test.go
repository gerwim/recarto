package graph

import (
	"fmt"
	"strings"
	"testing"
)

func TestBoundedConceptWindowMatchesExhaustiveScoring(t *testing.T) {
	t.Run("large", func(t *testing.T) { checkConceptWindow(t, 5000) })
	t.Run("medium", func(t *testing.T) { checkConceptWindow(t, 1250) })
}

func checkConceptWindow(t *testing.T, frequency int) {
	e := newTestEngine(t)
	var code strings.Builder
	code.WriteString("package p\nfunc Brassopal() {}\n")
	for _, name := range []string{"IndigoBolt", "BrassOpal", "Brass"} {
		for i := range conceptWindow + 8 {
			fmt.Fprintf(&code, "func %s%d() {}\n", name, i)
		}
	}
	indexGo(t, e, "colors.go", code.String())
	// Give the FTS index a background vocabulary outside this worktree.
	// The rowid gap exercises the conservative document-count bound.
	if _, err := e.st.DB.Exec(`WITH RECURSIVE seq(x) AS (
		SELECT 1 UNION ALL SELECT x+1 FROM seq WHERE x<?1*18/5
	)
	INSERT INTO nodes_fts_stem(rowid,node_id,name,location)
	SELECT 10*?1+x,'background'||x,CASE WHEN x<=?1 THEN 'brass'
		WHEN x<=2*?1 THEN 'opal' ELSE 'steel' END, 'orchid'
	FROM seq`, frequency); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text          string
		short, accept bool
	}{
		{"orchid brass opal indigo bolts", false, true},
		{"orchid brass opal", false, false},
		{"orchid brass steel", true, false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			ctx := t.Context()
			q := conceptQuery{words: strings.Fields(tc.text)}
			c := e.st.DB
			words, pairs := withSynonyms(q.words), compoundNames(q.words)
			exhaustive := orMatch(words) + " OR " + pairs
			plan, err := planConcepts(ctx, c, words)
			if err != nil {
				t.Fatal(err)
			}
			filter := plan.filter(exhaustive, pairs)
			if filter == "" || len(plan.paired) != 2 || plan.base <= 0 {
				t.Fatalf("expected a mixed filter, got %+v", plan)
			}
			read := func(match string) []conceptHit {
				t.Helper()
				hits, err := textHits(ctx, c, "/wt", textQuery{table: "nodes_fts_stem", match: match, describe: true}, "", "", conceptWindow)
				if err != nil {
					t.Fatal(err)
				}
				return hits
			}
			trial := read(filter)
			short := len(trial) < conceptWindow
			if short != tc.short || (!short && trial[conceptWindow-1].result.Score > plan.bound()) != tc.accept {
				t.Fatalf("unexpected trial: %d rows, cutoff %g", len(trial), plan.bound())
			}
			want := read(exhaustive)
			got, err := q.conceptHits(ctx, c, "/wt", "", "", 5)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != conceptWindow || len(want) != conceptWindow {
				t.Fatalf("got %d hits, exhaustive %d", len(got), len(want))
			}
			for i, x := range want {
				r := got[i].result
				if r.NodeID != x.result.NodeID || r.Score != x.result.Score {
					t.Fatalf("rank %d: %s (%g), exhaustive %s (%g)", i, r.Name, r.Score, x.result.Name, x.result.Score)
				}
			}
		})
	}
}
