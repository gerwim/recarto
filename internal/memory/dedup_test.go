package memory

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/store/storetest"
)

func TestRecordReinforcesClosestDuplicate(t *testing.T) {
	e := newTestEngine(t, clock.Real{})
	const body = "fresh checkouts must generate the protobuf sources before building the api"
	const near = body + " locally"
	if j := jaccard(shingleSet(body), shingleSet(near)); j < dedupThreshold || j == 1 {
		t.Fatalf("fixture similarity %f", j)
	}
	if bandHashes(minHashSignature(shingleSet(body)))[0] != bandHashes(minHashSignature(shingleSet(near)))[0] {
		t.Fatal("fixture should share the first MinHash band")
	}
	weakID := insertActive(t, e, KindLearning, near, 1)
	exactID := insertActive(t, e, KindLearning, body, 1)
	id, reinforced, _, err := e.Record(t.Context(), NewMemory{Kind: KindLearning, Body: body})
	if err != nil || !reinforced || id != exactID {
		t.Fatalf("got %q reinforced=%v err=%v, want exact %q over %q", id, reinforced, err, exactID, weakID)
	}
}

func TestDedupProbesBandAndHash(t *testing.T) {
	e := newTestEngine(t, clock.Real{})
	args := bandArgs([lshBands]uint64{}, string(KindLearning))
	plan := strings.Join(storetest.Plan(t, e.st.DB, dedupCandidatesSQL, args...), "\n")
	if !strings.Contains(plan, "idx_memory_minhash_lookup (band=? AND hash=?)") ||
		!strings.Contains(plan, "SEARCH m USING") {
		t.Fatalf("each record should probe only matching bands and memory IDs:\n%s", plan)
	}
}

func TestDifferentClaimsSurviveWriteAndCompaction(t *testing.T) {
	for name, pair := range map[string][2]string{
		"negation": {
			"workers should delete remote reports after the final upload has succeeded",
			"workers should not delete remote reports after the final upload has succeeded",
		},
		"timeout": {
			"stop retrying after 15 seconds when an upstream connection times out",
			"stop retrying after 30 seconds when an upstream connection times out",
		},
		"toggle": {
			"enable the background cleanup process when a new agent session starts",
			"disable the background cleanup process when a new agent session starts",
		},
		"command": {
			"run the release command with `--dry-run` before publishing a package to production",
			"run the release command with `--force` before publishing a package to production",
		},
		"code literal": {
			"pass `local` as the deployment target when running integration tests from this repository",
			"pass `staging` as the deployment target when running integration tests from this repository",
		},
		"symbol": {
			"invoke EnqueueWork for each pending job before closing the original queue",
			"invoke CancelWork for each pending job before closing the original queue",
		},
		"operator": {
			"run cleanup when remaining <= budget after completing the original background task",
			"run cleanup when remaining >= budget after completing the original background task",
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTestEngine(t, clock.Real{})
			ctx := t.Context()
			if j := jaccard(shingleSet(pair[0]), shingleSet(pair[1])); j < dedupThreshold {
				t.Fatalf("fixture never considered for merging: Jaccard=%.3f", j)
			}
			a, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision, Body: pair[0]})
			if err != nil {
				t.Fatal(err)
			}
			b, reinforced, conflicts, err := e.Record(ctx, NewMemory{Kind: KindDecision, Body: pair[1]})
			if err != nil || reinforced || a == b {
				t.Fatalf("changed instruction reinforced the original: %v", err)
			}
			if len(conflicts) != 1 || conflicts[0].ID != a {
				t.Fatalf("missing conflict warning: %+v", conflicts)
			}
			n, err := sweepTest(ctx, e)
			if err != nil || n != 0 {
				t.Fatalf("compaction merged %d: %v", n, err)
			}
		})
	}
}

func TestDistinctBugsAndTodosAcrossImports(t *testing.T) {
	for name, pair := range map[string][2]ImportMemory{
		"bug causes": {
			{Kind: KindBug, Title: "worker exits unexpectedly", Extra: map[string]any{"root_cause": "database lock timeout"}},
			{Kind: KindBug, Title: "worker exits unexpectedly", Extra: map[string]any{"root_cause": "expired signing key"}},
		},
		"todo branches": {
			{Kind: KindTodo, Title: "publish artifact", Branch: "release-a"},
			{Kind: KindTodo, Title: "publish artifact", Branch: "release-b"},
		},
		"todo titles": {
			{Kind: KindTodo, Title: "publish artifact"},
			{Kind: KindTodo, Title: "update changelog"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTestEngine(t, clock.Real{})
			ctx := t.Context()
			for i, im := range pair {
				im.ID = []string{"a", "b"}[i]
				im.Body = "same wording for the shared details of this record"
				if out, _, err := e.ImportMemory(ctx, im); err != nil || out != ImportInserted {
					t.Fatalf("record %s: got outcome %v, err %v", im.ID, out, err)
				}
			}
			n, err := sweepTest(ctx, e)
			if err != nil || n != 0 {
				t.Fatalf("compaction merged %d: %v", n, err)
			}
		})
	}
}
