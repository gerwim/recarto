//go:build retrieval_eval

package graph

import "testing"

func TestSearchTraceKeepsOrderAndScope(t *testing.T) {
	var trace SearchTrace
	ctx := trace.Context(t.Context())
	a, b := conceptHit{result: SearchResult{NodeID: "a"}}, conceptHit{result: SearchResult{NodeID: "b"}}
	rows := []*conceptHit{&a, &b}
	traceSearch(ctx, "early", rows)
	rows[0], rows[1] = rows[1], rows[0]
	traceSearch(t.Context(), "early", rows)
	traceSearch(ctx, "empty", []conceptHit{})
	traceSearch(ctx, "compared", []passage{{hit: b}, {hit: a}})
	traceSearch(ctx, "direct", &a)
	traceSearch(ctx, "direct", &b)
	if trace.Stages["compared"][1] != "a" || trace.Stages["direct"][1] != "b" {
		t.Fatal("body and contextual order should be independent")
	}
	if trace.Stages["early"][0] != "a" || trace.Stages["empty"] == nil || trace.Stages["skipped"] != nil {
		t.Fatalf("trace lost a snapshot: %v", trace.Stages)
	}
}
