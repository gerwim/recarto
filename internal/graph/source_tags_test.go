package graph

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiteralWindowsAreContextIndependent(t *testing.T) {
	for _, phrase := range []string{"error: %s.", "quota exceeded", "file (missing)", "État refusé", "日本語 文字列"} {
		filter := literalFilter(phrase)
		if filter == "" {
			t.Errorf("no candidates for %q", phrase)
			continue
		}
		// Check a match inside a larger token, including when a
		// neighbouring operator could itself introduce a new window.
		tags := " " + sourceTags("test.js", []byte("abc.x"+phrase+"y + 3")) + " "
		for _, term := range strings.Split(filter, " AND ") {
			if !strings.Contains(tags, " "+term+" ") {
				t.Errorf("missing window %q for %q", term, phrase)
			}
		}
	}
	for _, op := range []string{"*** ***", "val := next", "lhs == rhs", "++i   ++j"} {
		if got := literalFilter(op); got != "" {
			t.Errorf("indexing punctuation in %q: %v", op, got)
		}
	}
}

func TestSourceIndexNarrowsLargeScopesAndVerifiesCandidates(t *testing.T) {
	const phrase = "unmapped request"
	files := make(map[string][]byte)
	for i := range maxLiteralFiles + 1 {
		files[fmt.Sprintf("init%d.go", i)] = []byte("package files\n")
	}
	// Both strings have the same bytes across the space. Only one
	// contains the requested phrase.
	files["tests/example.go"] = []byte("package files\n// snapped requisite\n")
	files["zz.go"] = []byte("package files\nfunc Emit(){panic(\"" + phrase + "\")}\n")
	e, wt := indexedWorktree(t, files)
	ctx := t.Context()
	hits, more, err := e.LiteralEvidence(ctx, wt, phrase, nil)
	if err != nil || more || len(hits) != 1 || hits[0].Symbol != "Emit" {
		t.Fatalf("broad scope: got %v, partial %v, err %v", hits, more, err)
	}
	paths, _, _, err := e.literalFiles(ctx, wt, phrase, nil)
	if err != nil || len(paths) != 2 {
		t.Fatalf("candidate files: %v %v", paths, err)
	}
	if hits, more, err = e.LiteralEvidence(ctx, wt, "a b", nil); err != nil || len(hits) != 0 || !more {
		t.Fatalf("unfilterable phrase: got %v, partial %v, err %v", hits, more, err)
	}
}

func TestSourceIndexTracksFileVersionsAndWorktrees(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	wt, other := t.TempDir(), t.TempDir()
	write := func(root, phrase string) {
		t.Helper()
		text := "package p\n// " + phrase + "\n"
		writeFile(t, root, "main.go", text)
		if err := e.ReindexFileIncremental(ctx, root, "main.go", []byte(text), 1, int64(len(text))); err != nil {
			t.Fatal(err)
		}
	}
	check := func(root, phrase string, want int) {
		t.Helper()
		hits, more, err := e.LiteralEvidence(ctx, root, phrase, nil)
		if err != nil || more || len(hits) != want {
			t.Fatalf("%s: %v partial=%v err=%v", phrase, hits, more, err)
		}
	}
	write(wt, "build selected")
	write(other, "build selected")
	write(wt, "cycle started")
	check(wt, "build selected", 0)
	check(wt, "cycle started", 1)
	check(other, "build selected", 1)
	if err := os.Remove(filepath.Join(wt, "main.go")); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check(wt, "cycle started", 0)
	check(other, "build selected", 1)
	var rows int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM source_fts`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("orphaned postings: %d %v", rows, err)
	}
}

func TestBackfillSourceIndexLeavesGraphAndHistoryAlone(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"queue.rs": []byte(`fn run(){panic!("empty queue")}`),
		"index.js": []byte(`function send(){throw Error("empty queue")}`),
		"task.go":  []byte(`package p; func Start(){panic("empty queue")}`),
	})
	ctx := t.Context()
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB.Exec(`UPDATE files SET source_rowid=NULL, reparse=(path='index.js'), refresh_terms=(path='task.go');
        CREATE TRIGGER keep_refs BEFORE DELETE ON edges BEGIN SELECT RAISE(ABORT,'rewrote edge'); END;
        CREATE TRIGGER keep_nodes BEFORE DELETE ON nodes BEGIN SELECT RAISE(ABORT,'rewrote nodes'); END;`); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"before", "after"} {
		if step == "after" {
			if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
				t.Fatal(err)
			}
		}
		got, partial, err := e.LiteralEvidence(ctx, wt, "empty queue", nil)
		if err != nil || partial || len(got) != 3 {
			t.Fatalf("%s: %v partial=%v %v", step, got, partial, err)
		}
	}
	for sql, want := range map[string]int{
		"SELECT count(*) FROM files WHERE source_rowid IS NULL OR refresh_terms OR reparse": 0,
		"SELECT count(*) FROM source_fts":   3,
		"SELECT count(*) FROM graph_deltas": 0,
	} {
		var got int
		if err := e.st.DB.QueryRow(sql).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %d %v", sql, got, err)
		}
	}
}
