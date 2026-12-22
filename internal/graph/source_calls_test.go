package graph

import (
	"fmt"
	"strings"
	"testing"
)

func TestCalleeSitesChargeOneSlotPerExpression(t *testing.T) {
	const code = "package demo\nfunc Run() { Open(); Flush(); Open() }\nfunc Open() {}\nfunc Flush() {}\nfunc Alternative() {}\nfunc Guess() {}\n"
	e, wt := indexedWorktree(t, map[string][]byte{"run.go": []byte(code)})
	ctx := t.Context()
	hits, err := e.SymbolsNamed(ctx, wt, []string{"Run"}, 1)
	if err != nil || len(hits) != 1 {
		t.Fatalf("Run: %v %v", hits, err)
	}
	anchor := hits[0]
	const add = `INSERT INTO edge_candidates(edge_id,dst_node_id,confidence,method)
	SELECT (SELECT id FROM edges WHERE src_node_id=? AND kind='calls' ORDER BY start_byte LIMIT 1),id,?,'test'
	FROM nodes WHERE name=?`
	for name, c := range map[string]float64{"Alternative": .8, "Guess": .1} {
		if _, err := e.st.DB.ExecContext(ctx, add, anchor.NodeID, c, name); err != nil {
			t.Fatal(err)
		}
	}
	sites, more, err := e.CalleeSites(ctx, wt, anchor, 2)
	if err != nil || len(sites) != 2 || !more || len(sites[0].Targets) != 2 || len(sites[1].Targets) != 1 {
		t.Fatalf("want two sites and one omitted, got %+v more=%v err=%v", sites, more, err)
	}
	if sites[0].Line != sites[1].Line || sites[0].StartByte >= sites[1].StartByte || sites[1].Targets[0].Definition.Name != "Flush" {
		t.Fatalf("merged sites on one line: %+v", sites)
	}
	for _, s := range sites {
		for _, tgt := range s.Targets {
			if tgt.Definition.Ref() == "" || tgt.Definition.Name == "Guess" || tgt.Confidence == "low" {
				t.Fatalf("unverified target: %+v", tgt)
			}
		}
	}
	sites, more, err = e.CalleeSites(ctx, wt, anchor, 3)
	if err != nil || more || len(sites) != 3 || sites[2].Targets[0].Definition.Name != "Open" {
		t.Fatalf("repeated site disappeared: %+v %v %v", sites, more, err)
	}
	other, _, err := e.CalleeSites(ctx, t.TempDir(), anchor, 4)
	if err != nil || len(other) != 0 {
		t.Fatal("crossed worktree boundary")
	}
}

func TestCalleeSitesTruncatedGroupIsNeverUnique(t *testing.T) {
	var code strings.Builder
	code.WriteString("package demo\nfunc Run() { Act() }\nfunc Act() {}\n")
	for i := range 160 {
		fmt.Fprintf(&code, "func Alternate%d() {}\n", i)
	}
	e, wt := indexedWorktree(t, map[string][]byte{"run.go": []byte(code.String())})
	ctx := t.Context()
	hits, err := e.SymbolsNamed(ctx, wt, []string{"Run"}, 1)
	if err != nil || len(hits) != 1 {
		t.Fatal(err)
	}
	anchor := hits[0]
	_, err = e.st.DB.ExecContext(ctx, `INSERT INTO edge_candidates(edge_id,dst_node_id,confidence,method)
	SELECT (SELECT id FROM edges WHERE src_node_id=? AND kind='calls' LIMIT 1),id,.8,'test' FROM nodes WHERE name LIKE 'Alternate%'`, anchor.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	sites, more, err := e.CalleeSites(ctx, wt, anchor, 2)
	if err != nil || !more || len(sites) != 0 {
		t.Errorf("partial targets looked complete: sites=%d more=%v: %v", len(sites), more, err)
	}
}

func TestCalleeSitesRefuseUnorderedEdgePrefix(t *testing.T) {
	code := "package demo\nfunc Run() { " + strings.Repeat("Act();", 70) + " }\nfunc Act() {}\n"
	e, wt := indexedWorktree(t, map[string][]byte{"run.go": []byte(code)})
	ctx := t.Context()
	hits, err := e.SymbolsNamed(ctx, wt, []string{"Run"}, 1)
	if err != nil || len(hits) != 1 {
		t.Fatal(err)
	}
	sites, more, err := e.CalleeSites(ctx, wt, hits[0], 5)
	if err != nil || !more || len(sites) != 0 {
		t.Errorf("an arbitrary edge prefix could change the pair selected: sites=%d more=%v: %v", len(sites), more, err)
	}
}
