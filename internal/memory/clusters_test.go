package memory

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/embedding"
)

type fixedEmbedder struct {
	id   string
	vecs map[string][]float32
}

func (f fixedEmbedder) ID() string { return f.id }
func (f fixedEmbedder) Embed(text string) []float32 {
	for k, v := range f.vecs {
		if strings.Contains(text, k) {
			return v
		}
	}
	return []float32{0, 0, 1}
}

func TestDiscoverClustersSharedRefsAndTagExclusion(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(1_000_000))
	e := newTestEngine(t, clk)
	e.SetEmbedder(nil) // shared-ref only
	ctx := context.Background()

	id1, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Store WAL", Body: "Alpha text about store wal",
		Refs: []Ref{{Type: RefFile, Value: "internal/store/store.go"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	id2, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Store Busy", Body: "Completely different phrasing about sqlite locks",
		Refs: []Ref{{Type: RefFile, Value: "internal/store/store.go"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Shares only a tag ref: must NOT cluster on refs alone.
	_, _, _, err = e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Tag only", Body: "Unrelated memory sharing only a tag",
		Refs: []Ref{{Type: RefTag, Value: "sqlite"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}

	rep, err := e.DiscoverClusters(ctx, ClusterOptions{MinSim: DefaultClusterMinSim})
	if err != nil {
		t.Fatal(err)
	}
	if rep.SemanticEnabled {
		t.Fatal("expected SemanticEnabled=false")
	}
	if len(rep.Clusters) != 1 {
		t.Fatalf("got %d clusters, want 1: %+v", len(rep.Clusters), rep.Clusters)
	}
	c := rep.Clusters[0]
	if len(c.Members) != 2 || c.Members[0].ID > c.Members[1].ID {
		t.Fatalf("unexpected members: %+v", c.Members)
	}
	gotIDs := map[string]bool{c.Members[0].ID: true, c.Members[1].ID: true}
	if !gotIDs[id1] || !gotIDs[id2] {
		t.Fatalf("cluster members = %v, want {%s, %s}", gotIDs, id1, id2)
	}
	if len(c.SharedRefs) != 1 || c.SharedRefs[0].Value != "internal/store/store.go" {
		t.Fatalf("SharedRefs = %+v", c.SharedRefs)
	}
	if c.HasSimilarity {
		t.Fatal("expected HasSimilarity=false when embedder is nil")
	}
}

func TestDiscoverClustersSemanticConnectedComponentsAndRanking(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(2_000_000))
	e := newTestEngine(t, clk)
	e.SetEmbedder(fixedEmbedder{
		id: "fake-v1",
		vecs: map[string][]float32{
			"key-A": {1, 0, 0},
			"key-B": {0.80, 0.60, 0}, // cos(A, B) = 0.80 >= 0.78
			"key-C": {0, 0, 1},       // orthogonal to A and B, linked to B by shared symbol
			// Larger high-savings cluster (D, E) on different ref/topic
			"key-D": {0, 1, 0},
			"key-E": {0, 0.99, 0.14}, // cos(D, E) ~ 0.99
		},
	})
	ctx := context.Background()

	_, _, _, _ = e.Record(ctx, NewMemory{
		Kind: KindDecision, Title: "A", Body: "key-A short", Branch: "main",
	})
	_, _, _, _ = e.Record(ctx, NewMemory{
		Kind: KindDecision, Title: "B", Body: "key-B short", Branch: "main",
		Refs: []Ref{{Type: RefSymbol, Value: "Engine.Compact"}},
	})
	_, _, _, _ = e.Record(ctx, NewMemory{
		Kind: KindDecision, Title: "C", Body: "key-C short", Branch: "main",
		Refs: []Ref{{Type: RefSymbol, Value: "Engine.Compact"}},
	})

	longText := strings.Repeat("word ", 120)
	_, _, _, _ = e.Record(ctx, NewMemory{
		Kind: KindPreference, Title: "D", Body: "key-D " + longText, Branch: "main",
	})
	_, _, _, _ = e.Record(ctx, NewMemory{
		Kind: KindPreference, Title: "E", Body: "key-E " + longText, Branch: "main",
	})

	rep, err := e.DiscoverClusters(ctx, ClusterOptions{MinSim: 0.78})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.SemanticEnabled {
		t.Fatal("expected SemanticEnabled=true")
	}
	if len(rep.Clusters) != 2 {
		t.Fatalf("got %d clusters, want 2", len(rep.Clusters))
	}
	// Cluster 0 must be the higher-savings {D, E} cluster.
	if rep.Clusters[0].Kind != KindPreference || len(rep.Clusters[0].Members) != 2 {
		t.Fatalf("top cluster = %+v, want preference size 2", rep.Clusters[0])
	}
	if rep.Clusters[0].EstimatedSavings < rep.Clusters[1].EstimatedSavings {
		t.Fatalf("clusters not sorted by savings desc: %d < %d", rep.Clusters[0].EstimatedSavings, rep.Clusters[1].EstimatedSavings)
	}
	if rep.Clusters[1].Kind != KindDecision || len(rep.Clusters[1].Members) != 3 {
		t.Fatalf("second cluster = %+v, want connected component of 3 decisions", rep.Clusters[1])
	}
	if !rep.Clusters[1].HasSimilarity || rep.Clusters[1].MaxSimilarity < 0.79 {
		t.Fatalf("expected MaxSimilarity >= 0.79, got %v (has=%v)", rep.Clusters[1].MaxSimilarity, rep.Clusters[1].HasSimilarity)
	}

	// Raising threshold to 0.85 breaks the semantic link A-B, leaving only {B, C} via shared symbol.
	repHigh, err := e.DiscoverClusters(ctx, ClusterOptions{MinSim: 0.85})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range repHigh.Clusters {
		if c.Kind == KindDecision && len(c.Members) != 2 {
			t.Fatalf("at min-sim 0.85 decision cluster size = %d, want 2", len(c.Members))
		}
	}
}

func TestDiscoverClustersDefaultEmbedderAndIsolation(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(3_000_000))
	e := newTestEngine(t, clk)
	e.SetEmbedder(embedding.Default())
	ctx := context.Background()

	// Two active memories with same kind & branch, no shared refs, distinct wording on same topic.
	_, r1, _, _ := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "WAL timeout", Body: "Configure SQLite WAL busy_timeout to avoid lock errors during concurrent writes", Branch: "main",
	})
	_, r2, _, _ := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "SQLite lock handling", Body: "Increase SQLite busy_timeout under write-ahead logging so parallel transactions wait rather than failing", Branch: "main",
	})
	if r1 || r2 {
		t.Fatalf("expected two distinct active memories, got reinforced=(%v, %v)", r1, r2)
	}
	// Different branch: must stay isolated even with identical text/ref.
	_, _, _, _ = e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Other branch", Body: "Configure SQLite WAL busy_timeout to avoid lock errors during concurrent writes", Branch: "feat",
	})
	// Different kind: must stay isolated.
	_, _, _, _ = e.Record(ctx, NewMemory{
		Kind: KindDecision, Title: "Other kind", Body: "Configure SQLite WAL busy_timeout to avoid lock errors during concurrent writes", Branch: "main",
	})
	// Superseded memory: must be excluded (use distinct body so it doesn't reinforce memory 1).
	idSup, _, _, _ := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Sup", Body: "Legacy superseded configuration note about old storage engine", Branch: "main",
		Refs: []Ref{{Type: RefFile, Value: "x.go"}},
	})
	_, _, _, _, _ = e.RecordReplacing(ctx, NewMemory{
		Kind: KindLearning, Title: "Active repl", Body: "Completely unrelated replacement text", Branch: "main",
		SupersedesID: idSup,
	})

	// Before DiscoverClusters, memory_vectors must have 0 rows (we never called Recall).
	var vecCount int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_vectors`).Scan(&vecCount); err != nil {
		t.Fatal(err)
	}
	if vecCount != 0 {
		t.Fatalf("expected 0 vectors before discovery, got %d", vecCount)
	}

	rep, err := e.DiscoverClusters(ctx, ClusterOptions{MinSim: 0.50})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Clusters) != 1 || len(rep.Clusters[0].Members) != 2 {
		t.Fatalf("expected 1 cluster of size 2, got %+v", rep.Clusters)
	}

	// Strictly read-only: memory_vectors must still have 0 rows.
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_vectors`).Scan(&vecCount); err != nil {
		t.Fatal(err)
	}
	if vecCount != 0 {
		t.Fatalf("DiscoverClusters must not write to memory_vectors, got %d rows", vecCount)
	}
}

func TestDiscoverClustersMinSimValidation(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(4_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	for _, bad := range []float64{0, -0.1, 1.01, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := e.DiscoverClusters(ctx, ClusterOptions{MinSim: bad}); err == nil {
			t.Errorf("expected error for MinSim=%v", bad)
		}
	}
}
