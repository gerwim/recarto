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

func mustRecordActive(t *testing.T, e *Engine, nm NewMemory) string {
	t.Helper()
	ctx := context.Background()
	id, reinforced, _, err := e.Record(ctx, nm)
	if err != nil {
		t.Fatalf("Record(%q) error: %v", nm.Title, err)
	}
	if reinforced {
		t.Fatalf("Record(%q) unexpectedly reinforced an existing memory (%s)", nm.Title, id)
	}
	rec, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID(%s) error: %v", id, err)
	}
	if rec == nil || rec.Status != "active" || rec.Kind != nm.Kind || rec.Branch != nm.Branch {
		t.Fatalf("GetByID(%s) = %+v, want active kind=%s branch=%q", id, rec, nm.Kind, nm.Branch)
	}
	return id
}

func assertClusterMembers(t *testing.T, c MemoryCluster, wantIDs ...string) {
	t.Helper()
	if len(c.Members) != len(wantIDs) {
		t.Fatalf("cluster has %d members, want %d: %+v", len(c.Members), len(wantIDs), c.Members)
	}
	got := make(map[string]bool, len(c.Members))
	for i, m := range c.Members {
		if i > 0 && !(c.Members[i-1].ID < m.ID) {
			t.Fatalf("cluster members not strictly sorted by ID asc: %q >= %q", c.Members[i-1].ID, m.ID)
		}
		got[m.ID] = true
	}
	for _, id := range wantIDs {
		if !got[id] {
			t.Fatalf("cluster members %v missing expected ID %s", got, id)
		}
	}
}

func TestDiscoverClustersSharedRefsAndTagExclusion(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(1_000_000))
	e := newTestEngine(t, clk)
	e.SetEmbedder(nil) // shared-ref only
	ctx := context.Background()

	id1 := mustRecordActive(t, e, NewMemory{
		Kind: KindLearning, Title: "Store WAL", Body: "Alpha text about store wal",
		Refs:   []Ref{{Type: RefFile, Value: "internal/store/store.go"}, {Type: RefTag, Value: "storage"}},
		Branch: "main",
	})
	id2 := mustRecordActive(t, e, NewMemory{
		Kind: KindLearning, Title: "Store Busy", Body: "Completely different phrasing about sqlite locks",
		Refs:   []Ref{{Type: RefFile, Value: "internal/store/store.go"}, {Type: RefTag, Value: "storage"}},
		Branch: "main",
	})
	idTag1 := mustRecordActive(t, e, NewMemory{
		Kind: KindLearning, Title: "Tag only A", Body: "First unrelated memory sharing only a tag anchor",
		Refs:   []Ref{{Type: RefTag, Value: "sqlite"}},
		Branch: "main",
	})
	idTag2 := mustRecordActive(t, e, NewMemory{
		Kind: KindLearning, Title: "Tag only B", Body: "Second distinct note carrying the exact same tag",
		Refs:   []Ref{{Type: RefTag, Value: "sqlite"}},
		Branch: "main",
	})
	if idTag1 == idTag2 {
		t.Fatalf("expected distinct tagged records, got same id %s", idTag1)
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
	assertClusterMembers(t, c, id1, id2)
	wantRef := Ref{Type: RefFile, Value: "internal/store/store.go"}
	if len(c.SharedRefs) != 1 || c.SharedRefs[0] != wantRef {
		t.Fatalf("SharedRefs = %+v, want [%+v]", c.SharedRefs, wantRef)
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

	idA := mustRecordActive(t, e, NewMemory{
		Kind: KindDecision, Title: "A", Body: "key-A short", Branch: "main",
	})
	idB := mustRecordActive(t, e, NewMemory{
		Kind: KindDecision, Title: "B", Body: "key-B short", Branch: "main",
		Refs: []Ref{{Type: RefSymbol, Value: "Engine.Compact"}},
	})
	idC := mustRecordActive(t, e, NewMemory{
		Kind: KindDecision, Title: "C", Body: "key-C short", Branch: "main",
		Refs: []Ref{{Type: RefSymbol, Value: "Engine.Compact"}},
	})

	longText := strings.Repeat("word ", 120)
	idD := mustRecordActive(t, e, NewMemory{
		Kind: KindPreference, Title: "D", Body: "key-D " + longText, Branch: "main",
	})
	idE := mustRecordActive(t, e, NewMemory{
		Kind: KindPreference, Title: "E", Body: "key-E " + longText, Branch: "main",
	})
	_ = mustRecordActive(t, e, NewMemory{
		Kind: KindPreference, Title: "D feat", Body: "key-D feature branch note without overlapping shingles", Branch: "feat",
	})
	_ = mustRecordActive(t, e, NewMemory{
		Kind: KindPreference, Title: "D global", Body: "key-D global scope note completely separate phrasing", Branch: "",
	})

	rep, err := e.DiscoverClusters(ctx, ClusterOptions{MinSim: 0.78})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.SemanticEnabled {
		t.Fatal("expected SemanticEnabled=true")
	}
	if len(rep.Clusters) != 2 {
		t.Fatalf("got %d clusters, want 2: %+v", len(rep.Clusters), rep.Clusters)
	}
	if rep.Clusters[0].Kind != KindPreference {
		t.Fatalf("top cluster kind = %s, want preference", rep.Clusters[0].Kind)
	}
	assertClusterMembers(t, rep.Clusters[0], idD, idE)
	if rep.Clusters[0].EstimatedSavings < rep.Clusters[1].EstimatedSavings {
		t.Fatalf("clusters not sorted by savings desc: %d < %d", rep.Clusters[0].EstimatedSavings, rep.Clusters[1].EstimatedSavings)
	}
	if rep.Clusters[1].Kind != KindDecision {
		t.Fatalf("second cluster kind = %s, want decision", rep.Clusters[1].Kind)
	}
	assertClusterMembers(t, rep.Clusters[1], idA, idB, idC)
	if !rep.Clusters[1].HasSimilarity || rep.Clusters[1].MaxSimilarity < 0.79 {
		t.Fatalf("expected MaxSimilarity >= 0.79, got %v (has=%v)", rep.Clusters[1].MaxSimilarity, rep.Clusters[1].HasSimilarity)
	}

	// Raising threshold to 0.85 breaks the semantic link A-B, leaving only {B, C} via shared symbol.
	repHigh, err := e.DiscoverClusters(ctx, ClusterOptions{MinSim: 0.85})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range repHigh.Clusters {
		if c.Kind == KindDecision {
			assertClusterMembers(t, c, idB, idC)
		}
	}
}

func TestDiscoverClustersDefaultEmbedderAndIsolation(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(3_000_000))
	e := newTestEngine(t, clk)
	e.SetEmbedder(embedding.Default())
	ctx := context.Background()

	// Same-kind, same-branch semantic pair (no shared refs).
	id1 := mustRecordActive(t, e, NewMemory{
		Kind: KindLearning, Title: "WAL timeout", Body: "Configure SQLite WAL busy_timeout to avoid lock errors during concurrent writes", Branch: "main",
	})
	id2 := mustRecordActive(t, e, NewMemory{
		Kind: KindLearning, Title: "SQLite lock handling", Body: "Increase SQLite busy_timeout under write-ahead logging so parallel transactions wait rather than failing", Branch: "main",
	})
	if id1 == id2 {
		t.Fatalf("expected distinct semantic pair IDs, got %s", id1)
	}

	// Branch isolation: main vs feat vs repo-global "" sharing the same file ref.
	idMainIso := mustRecordActive(t, e, NewMemory{
		Kind: KindPreference, Title: "Main branch anchor", Body: "Document parser retry backoff constants for cold repository scans",
		Refs: []Ref{{Type: RefFile, Value: "internal/store/branch_iso.go"}}, Branch: "main",
	})
	idFeatIso := mustRecordActive(t, e, NewMemory{
		Kind: KindPreference, Title: "Feat branch anchor", Body: "Track incremental graph index checkpoints during feature work",
		Refs: []Ref{{Type: RefFile, Value: "internal/store/branch_iso.go"}}, Branch: "feat",
	})
	idGlobalIso := mustRecordActive(t, e, NewMemory{
		Kind: KindPreference, Title: "Global anchor", Body: "Keep repository-wide migration order deterministic across hosts",
		Refs: []Ref{{Type: RefFile, Value: "internal/store/branch_iso.go"}}, Branch: "",
	})
	if idMainIso == idFeatIso || idMainIso == idGlobalIso || idFeatIso == idGlobalIso {
		t.Fatalf("expected pairwise distinct branch-isolation IDs: %s, %s, %s", idMainIso, idFeatIso, idGlobalIso)
	}

	// Kind isolation: KindDecision vs KindLearning on main with identical text.
	idOtherKind := mustRecordActive(t, e, NewMemory{
		Kind: KindDecision, Title: "Other kind", Body: "Configure SQLite WAL busy_timeout to avoid lock errors during concurrent writes", Branch: "main",
	})
	if idOtherKind == id1 {
		t.Fatalf("expected distinct kind-isolation ID, got %s", idOtherKind)
	}

	// Superseded-status exclusion: both share KindLearning, Branch "main", and file ref.
	idSup := mustRecordActive(t, e, NewMemory{
		Kind: KindLearning, Title: "Sup", Body: "Color palette theme note for legacy syntax highlighting",
		Refs: []Ref{{Type: RefFile, Value: "internal/store/legacy.go"}}, Branch: "main",
	})
	idRepl, rRepl, replaced, _, err := e.RecordReplacing(ctx, NewMemory{
		Kind: KindLearning, Title: "Active repl", Body: "Keyboard shortcut bindings for split terminal panes",
		Refs: []Ref{{Type: RefFile, Value: "internal/store/legacy.go"}}, Branch: "main", SupersedesID: idSup,
	})
	if err != nil || rRepl || !replaced || idRepl == idSup {
		t.Fatalf("RecordReplacing = (id=%s, reinforced=%v, replaced=%v, err=%v)", idRepl, rRepl, replaced, err)
	}
	if supRec, err := e.GetByID(ctx, idSup); err != nil || supRec == nil || supRec.Status != "superseded" {
		t.Fatalf("superseded record = %+v, err=%v", supRec, err)
	}
	if replRec, err := e.GetByID(ctx, idRepl); err != nil || replRec == nil || replRec.Status != "active" {
		t.Fatalf("replacement record = %+v, err=%v", replRec, err)
	}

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
	if !rep.SemanticEnabled {
		t.Fatal("expected SemanticEnabled=true")
	}
	if len(rep.Clusters) != 1 {
		t.Fatalf("expected 1 cluster, got %d: %+v", len(rep.Clusters), rep.Clusters)
	}
	c := rep.Clusters[0]
	if c.Kind != KindLearning || c.Branch != "main" || !c.HasSimilarity || c.MaxSimilarity < 0.50 {
		t.Fatalf("unexpected cluster metadata: %+v", c)
	}
	assertClusterMembers(t, c, id1, id2)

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
