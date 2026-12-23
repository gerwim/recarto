package graph

import (
	"context"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

// TestCallNeighborsPlanDrivesFromConstrainedTable pins the join order of the
// trace neighbor queries. Without a forced order the (stat-less) planner is free
// to drive the callers query from `files` — enumerating every call edge in the
// worktree per hop, which turned `graph callers ExecuteAsync` (an aggregated
// 128-definition root) into a 21-second query on graphql-platform. The CROSS
// JOIN form pins the driver to the IN-constrained table, making the plan
// independent of table sizes and ANALYZE state.
func TestCallNeighborsPlanDrivesFromConstrainedTable(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "a.go", "package p\nfunc A(){ B() }\nfunc B(){}")
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}

	// The pathological shape is a wide aggregated root: many ids in the IN list.
	const nIDs = 128
	args := make([]any, 0, nIDs+2)
	for range nIDs {
		args = append(args, "x")
	}
	args = append(args, wt, 0.0)

	// The driver appears as "SEARCH <alias> USING ..." or (tiny table) "SCAN <alias>".
	callers := storetest.Plan(t, e.st.DB, callQuery{direction: "callers"}.statement(nIDs), args...)[0]
	if !strings.Contains(callers+" ", " ec ") {
		t.Fatalf("callers neighbor query must drive from edge_candidates (ec), got first step: %s", callers)
	}
	callees := storetest.Plan(t, e.st.DB, callQuery{direction: "callees"}.statement(nIDs), args...)[0]
	if !strings.Contains(callees+" ", " ed ") {
		t.Fatalf("callees neighbor query must drive from edges (ed), got first step: %s", callees)
	}
}

// The first index runs before ANALYZE. For each non-call edge SQLite
// must probe symbol names. Starting from all files in the worktree and
// reading all their nodes made a clean Tokio index take over 20x longer.
func TestNonCallTargetPlanUsesNamesBeforeAnalyze(t *testing.T) {
	e := newTestEngine(t)
	plan := storetest.Plan(t, e.st.DB, `SELECT (`+nonCallTarget+`) FROM edges WHERE kind <> 'calls'`, "/wt")
	var simple, qualified bool
	for _, step := range plan {
		if strings.HasPrefix(step, "SCAN n") || strings.Contains(step, "idx_nodes_file") {
			t.Fatalf("non-call lookup enumerates declarations: %v", plan)
		}
		simple = simple || strings.Contains(step, "SEARCH n ") && strings.Contains(step, "(name=?")
		qualified = qualified || strings.Contains(step, "SEARCH n ") && strings.Contains(step, "(qualified_name=?")
	}
	if !simple || !qualified {
		t.Errorf("want indexed probes for simple and qualified names: %v", plan)
	}
}

func TestInterfaceDispatchProbesSharedImplementations(t *testing.T) {
	db := newTestEngine(t).st.DB
	db.SetMaxOpenConns(1) // recv_types is connection-local.
	if _, err := db.ExecContext(t.Context(), receiverTypes); err != nil {
		t.Fatal(err)
	}
	// A scan per call site can dominate the cost of indexing a worktree
	// with broad interfaces. Check both the expansion and the lookup.
	steps := storetest.Plan(t, db, stratInterface, "/wt")
	var expand, reuse bool
	for _, step := range steps {
		if strings.HasPrefix(step, "SEARCH m ") {
			expand = expand || strings.Contains(step, "(name=? AND parent_name=?)")
			reuse = reuse || strings.Contains(step, "type_name=?") && strings.Contains(step, "dst_name=?") && strings.Contains(step, "rooted=?")
		}
	}
	if !expand || !reuse {
		t.Fatalf("want indexed method expansion and a lookup by receiver and method: %v", steps)
	}
}
