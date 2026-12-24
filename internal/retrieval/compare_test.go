package retrieval

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/graph"
)

func TestCompareDefinitionsReservesEveryRepresentation(t *testing.T) {
	q := Interpret("When does the retry limit take effect?", nil)
	const guard = "if (retryLimit > 3) return"
	large := body(strings.Repeat("padding()", 20) + "\n" + guard)
	large.Definition.Statements = []graph.StatementSpan{{Start: 0, End: 180, Line: 7}, {Start: 181, End: 181 + len(guard), Line: 8, Control: true}}
	small := body("return defaultLimit()")
	large.Origin, small.Origin = Subject, Subject
	cost := func(p Passage) int { return len(p.Text) + 3 + p.Index }
	capacity := len(guard) + len(small.Definition.Text) + 7
	for _, in := range [][]Candidate{{large, small}, {small, large}} {
		for _, limit := range []int{capacity - 1, capacity, 500} {
			got := CompareDefinitions(q, in, limit, cost)
			if limit < capacity {
				if got != nil {
					t.Errorf("dropped one of two alternatives: %+v", got)
				}
				continue
			}
			if len(got) != 2 || cost(got[0])+cost(got[1]) > limit {
				t.Fatalf("budget %d: %+v", limit, got)
			}
			for i, p := range got {
				want := in[i].Definition.Text
				if len(want) > limit {
					want = guard
				}
				if p.Index != i || p.Text != want || p.Excerpt != (want == guard) {
					t.Fatalf("budget %d: %+v, want %s", limit, p, want)
				}
			}
		}
	}
}

func TestCompareDefinitionsRequiresGroundedAlternatives(t *testing.T) {
	selectPair := func(a, b string, origin Origin) []Passage {
		c, d := body(a), body(b)
		c.Origin, d.Origin = Subject, origin
		return CompareDefinitions(Interpret("How is the retry limit chosen?", nil), []Candidate{c, d}, 200, raw)
	}
	for _, pair := range [][]Passage{
		selectPair("retryLimit", "", Subject),
		selectPair("retryLimit", "limit", Ranked),
		selectPair("key", "value", Subject),
		selectPair("limit", "value", Subject),
	} {
		if pair != nil {
			t.Errorf("unsupported comparison: %+v", pair)
		}
	}
	if len(selectPair("limit = 3", "limit = 4", Subject)) != 2 {
		t.Error("missing shared term")
	}
	if len(selectPair("retryLimit", "value", Subject)) != 2 {
		t.Error("missing independent support")
	}
}
