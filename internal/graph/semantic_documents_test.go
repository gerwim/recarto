package graph

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/gerwim/recarto/internal/store"
)

func readDocuments(t *testing.T, e *Engine, path string) (string, []byte) {
	t.Helper()
	var recipe sql.NullString
	var data []byte
	if err := e.st.DB.QueryRow(`SELECT recipe,documents FROM semantic_files WHERE worktree='/wt' AND path=?`, path).Scan(&recipe, &data); err != nil {
		t.Fatal(err)
	}
	return recipe.String, data
}

func TestSemanticDocumentsFollowEdits(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newTestEngine(t)
	const path = "src/rules.go"
	indexGo(t, e, path, "package rules\n// Validate checks the inventory.\nfunc Validate() {}\n")
	recipe, first := readDocuments(t, e, path)
	if recipe != semanticRecipe || len(first) <= documentHeader {
		t.Fatalf("first record: %q, %d bytes", recipe, len(first))
	}
	indexGo(t, e, path, "package rules\n// Validate rejects expired reservations.\nfunc Validate() {}\n")
	_, edited := readDocuments(t, e, path)
	if len(edited) <= documentHeader || binary.LittleEndian.Uint64(first) != binary.LittleEndian.Uint64(edited) || bytes.Equal(first, edited) {
		t.Fatal("changing the comment should retain the row and replace its document")
	}
	for path, src := range map[string]string{
		"rules_test.go":    "package rules\nfunc TestValidate() {}",
		"generated/api.py": "def validate(): pass",
		"empty.rs":         "// empty file\n",
	} {
		indexGo(t, e, path, src)
		recipe, data := readDocuments(t, e, path)
		if recipe != semanticRecipe || len(data) != 0 {
			t.Errorf("%s: expected a completed file without documents, got %q with %d bytes", path, recipe, len(data))
		}
	}
	t.Setenv("RECARTO_SEMANTIC", "0")
	indexGo(t, e, path, "package rules\nfunc Accept() {}\n")
	if recipe, data := readDocuments(t, e, path); recipe != "" || len(data) > 0 {
		t.Fatal("an edit in lexical mode left stale documents")
	}
}

func TestSemanticDocumentsUpgradeWithoutReadingSource(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newTestEngine(t)
	const wt, token = "/wt", "unchanged"
	src := memSource{files: map[string]string{
		"a.go": "package worker\n// Sweep removes overdue entries.\nfunc Sweep() {}\nfunc Stop() {}",
		"b.rs": "/// Opens the work queue.\npub fn open() {}",
		"c.py": "def run():\n    \"\"\"Consume a pending job.\"\"\"\n    pass\n",
	}}
	ctx := t.Context()
	if err := e.ReconcileIfStale(ctx, wt, src, token); err != nil {
		t.Fatal(err)
	}
	journal := rowsIn(t, e, wt, 0, math.MaxInt64)
	expected := map[string][]byte{}
	for path := range src.files {
		_, data := readDocuments(t, e, path)
		if len(data) == 0 {
			t.Fatalf("%s had no documents", path)
		}
		expected[path] = data
	}
	if _, err := e.st.DB.Exec(`UPDATE semantic_files SET recipe=NULL, documents=NULL`); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"0", "fast"} {
		t.Setenv("RECARTO_SEMANTIC", mode)
		if !e.graphFresh(ctx, wt, token) {
			t.Fatalf("unnecessary refresh in %q mode", mode)
		}
	}
	t.Setenv("RECARTO_SEMANTIC", "1")
	if e.graphFresh(ctx, wt, token) {
		t.Fatal("did not detect pending documents")
	}
	progress := &phaseRecorder{}
	if err := e.ReconcileIfStale(ctx, wt, &errSource{}, token, WithProgress(progress)); err != nil {
		t.Fatal(err)
	}
	if !progress.saw("Preparing semantic search") || !e.graphFresh(ctx, wt, token) {
		t.Fatalf("document refresh not finished: %v", progress.phases)
	}
	for path, want := range expected {
		if recipe, data := readDocuments(t, e, path); recipe != semanticRecipe || !bytes.Equal(data, want) {
			t.Errorf("rebuilt documents for %s differ from fresh index", path)
		}
	}
	if got := rowsIn(t, e, wt, 0, math.MaxInt64); got != journal {
		t.Fatalf("upgrade changed journal count from %d to %d", journal, got)
	}
}

func TestSemanticDocumentsResumeIncompleteBatch(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "fast")
	e := newTestEngine(t)
	src := memSource{files: map[string]string{}}
	for i := range 130 {
		src.files[fmt.Sprintf("a%03d.go", i)] = "package a\nfunc Run() {}"
	}
	ctx := t.Context()
	if err := e.Reconcile(ctx, "/wt", src); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECARTO_SEMANTIC", "1")
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		more, err := refreshSemanticBatch(ctx, c, "/wt")
		if err == nil && !more {
			t.Error("one batch unexpectedly finished all files")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.refreshSemantic(canceled, "/wt", noopProgress{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled refresh: %v", err)
	}
	if recipe, _ := readDocuments(t, e, "a000.go"); recipe != semanticRecipe {
		t.Error("lost completed batch")
	}
	if recipe, _ := readDocuments(t, e, "a129.go"); recipe != "" {
		t.Error("lost pending batch")
	}
	if done, err := e.refreshSemantic(ctx, "/wt", noopProgress{}); err != nil || !done {
		t.Fatalf("resume: %v, %v", done, err)
	}
	if done, err := e.refreshSemantic(ctx, "/wt", noopProgress{}); err != nil || done {
		t.Fatalf("repeat: %v, %v", done, err)
	}
}
