package graph

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// explainFirstStep returns the detail text of the first step in the query plan —
// the table SQLite drives the join from.
func explainFirstStep(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	return explainPlan(t, db, query, args...)[0]
}

// explainPlan returns the detail of every step of query's plan.
func explainPlan(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 {
		t.Fatal("empty query plan")
	}
	return steps
}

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
	args := make([]any, 0, nIDs+1)
	for range nIDs {
		args = append(args, "x")
	}
	args = append(args, wt)

	// The driver appears as "SEARCH <alias> USING ..." or (tiny table) "SCAN <alias>".
	callers := explainFirstStep(t, e.st.DB, callNeighborsQuery("callers", nIDs), args...)
	if !strings.Contains(callers+" ", " ec ") {
		t.Fatalf("callers neighbor query must drive from edge_candidates (ec), got first step: %s", callers)
	}
	callees := explainFirstStep(t, e.st.DB, callNeighborsQuery("callees", nIDs), args...)
	if !strings.Contains(callees+" ", " ed ") {
		t.Fatalf("callees neighbor query must drive from edges (ed), got first step: %s", callees)
	}
}

// The first index runs before ANALYZE. For each non-call edge SQLite
// must probe symbol names. Starting from all files in the worktree and
// reading all their nodes made a clean Tokio index take over 20x longer.
func TestNonCallTargetPlanUsesNamesBeforeAnalyze(t *testing.T) {
	e := newTestEngine(t)
	plan := explainPlan(t, e.st.DB, `SELECT (`+nonCallTarget+`) FROM edges WHERE kind <> 'calls'`, "/wt")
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
