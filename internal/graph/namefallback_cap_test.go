package graph

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Two consecutive calls can have the same eligible targets but different
// locality preferences. Compare the capped set and all winner fields
// against the full ordering, including ties on path and start offset.
func TestNameFallbackLocalityPerCaller(t *testing.T) {
	const lang = "go"
	m := &resolveMaps{files: make(map[string]fileInfo), callable: make(map[string][]*resolveNode)}
	k := fallbackKey{name: "Run", lang: lang, bare: true}
	paths := []string{"z/c.go", "y.go", "a.go", "a/c.go", "z/d/e.go", "z/b.go", "w/d.go", "y/b.go"}
	for i := 1; i <= maxFallbackTargets; i++ {
		path := paths[i%len(paths)]
		m.files[path] = fileInfo{id: path, lang: lang, path: path}
		n := &resolveNode{id: fmt.Sprint(100 - i), fileID: path, kind: "function", start: int64(i % 3)}
		m.callable[k.name] = append(m.callable[k.name], n)
		matches := k.targets(m)
		if len(matches) != i {
			t.Fatalf("got %d eligible, want %d", len(matches), i)
		}
		var window [fallbackLimit]denormWinner
		for _, caller := range []string{"z/d/e.go", "y.go", "unknown/main.go", "w/c.go", "a/c.go"} {
			want := slices.Clone(matches)
			for j := range want {
				want[j].sameFile = want[j].path == caller
				want[j].sameDir = topDir(want[j].path) == topDir(caller)
			}
			sort.Slice(want, func(i, j int) bool { return betterCandidate(want[i], want[j]) })
			want = want[:min(10, len(want))]
			if got := nearestTargets(matches, caller, &window); !slices.Equal(got, want) {
				t.Fatalf("%s with %d targets: got %+v, want %+v", caller, i, got, want)
			}
		}
	}
}

// TestNameFallbackSkipsHyperCommonNames locks the S5 fan-out cap: a name matching
// more than 50 callables across the repo is too ambiguous for the name-only
// fallback (it would emit 10 arbitrary 0.2-confidence targets and is what makes S5
// blow up at scale), so it yields no name candidate; a rare name still does.
func TestNameFallbackSkipsHyperCommonNames(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	for i := 0; i < 51; i++ { // 51 > 50 -> hyper-common
		writeFile(t, wt, fmt.Sprintf("u%02d.go", i), "package p\nfunc Ubiquitous(){}")
	}
	// No package match, so both calls reach the name fallback.
	writeFile(t, wt, "other/rare.go", "package p\nfunc Rare(){}")
	writeFile(t, wt, "caller.go", "package p\nfunc Caller(){ Ubiquitous(); Rare() }")
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}

	nameCands := func(dstName string) int {
		var n int
		if err := e.st.DB.QueryRow(`SELECT COUNT(*) FROM edge_candidates ec
			JOIN edges ed ON ed.id = ec.edge_id
			JOIN files f  ON f.id = ed.file_id
			WHERE f.worktree = ? AND ed.kind = 'calls'
			  AND ed.dst_name = ? AND ec.method = 'name'`, wt, dstName).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := nameCands("Ubiquitous"); got != 0 {
		t.Errorf("Ubiquitous (51 defs) got %d name candidates, want 0 (hyper-common cap)", got)
	}
	if got := nameCands("Rare"); got < 1 {
		t.Errorf("Rare (1 def) got %d name candidates, want >=1", got)
	}
}

// A different worktree, an unrelated language and ineligible methods must
// never change how a bare function call resolves. Check the boundary as the
// number of genuinely eligible definitions crosses it in both directions.
func TestNameFallbackCountsOnlyEligibleTargets(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	index := func(wt, path, src string) {
		t.Helper()
		if err := e.IndexFile(ctx, wt, path, []byte(src), 1, int64(len(src))); err != nil {
			t.Fatal(err)
		}
	}
	var goMethods, jsFunctions, otherRepo strings.Builder
	goMethods.WriteString("package p\n")
	otherRepo.WriteString("package q\n")
	for i := 0; i <= maxFallbackTargets; i++ {
		fmt.Fprintf(&goMethods, "type T%d struct{}\nfunc (T%d) Run() {}\n", i, i)
		fmt.Fprintf(&jsFunctions, "class Class%d { Run() {} }\n", i)
		otherRepo.WriteString("func Run() {}\n")
	}
	index("/wt", "foreign.js", jsFunctions.String())
	index("/wt", "methods.go", goMethods.String())
	index("/other", "unrelated.go", otherRepo.String())
	index("/wt", "caller.go", "package p\nfunc Call() { Run() }\n")
	const target = "func Run() {}\n"
	const filename = "targets.go"
	index("/wt", filename, "package p\n"+target)
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		var count int
		err := e.st.DB.QueryRow(`SELECT count(*) FROM edge_candidates ec
			JOIN edges ed ON ed.id=ec.edge_id WHERE ed.kind='calls' AND ed.dst_name='Run'`).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("got %d candidates, want %d (error %v)", count, want, err)
		}
	}
	check(1)
	for _, tc := range []struct{ defs, candidates int }{{maxFallbackTargets, 10}, {maxFallbackTargets + 1, 0}, {1, 1}} {
		src := []byte("package p\n" + strings.Repeat(target, tc.defs))
		if err := e.ReindexFileIncremental(ctx, "/wt", filename, src, 2, int64(len(src))); err != nil {
			t.Fatal(err)
		}
		check(tc.candidates)
		if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
			t.Fatal(err)
		}
		check(tc.candidates)
	}
}
