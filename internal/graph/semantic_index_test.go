package graph

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
)

func TestSemanticPoolRetainsBestInOrder(t *testing.T) {
	var w semanticWriter
	var f semanticFile
	for i, name := range []string{"Remove", "Delete", "Save", "Refresh", "Publish", "Publish", "Publish", "Publish"} {
		w.add(&f, int64(i+1), &nodeRow{kind: "function", name: name}, "")
	}
	model := embedding.Default()
	p := semanticPool{projection: model.Project(model.Embed(semanticText("Publish", "", "", ""))), limit: 2}
	if err := p.scan(t.Context(), "code.go", f.data); err != nil {
		t.Fatal(err)
	}
	p.trim()
	if len(p.top) != 2 || p.top[0].id != 5 || p.top[1].id != 6 || p.top[1].score < .999 {
		t.Fatalf("unstable window: %v", p.top)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.scan(ctx, "code.go", f.data); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan: %v", err)
	}
	p.top = nil
	broken := make([]byte, documentHeader+1)
	binary.LittleEndian.PutUint16(broken[8:], 5000)
	for _, record := range [][]byte{broken[:4], broken, make([]byte, 3*documentHeader)} {
		if err := p.scan(t.Context(), "code.go", record); err != nil || len(p.top) != 0 {
			t.Fatalf("invalid record: %v, %v", p.top, err)
		}
	}
}

func TestSemanticPoolValidatesScopeAndOwnership(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newTestEngine(t)
	ctx := t.Context()
	const path = "src/code.go"
	const content = "package code\nfunc ApplyDiscount() {}"
	indexGo(t, e, path, content)
	indexGo(t, e, "src/util.go", "package code\nfunc OtherOperation() {}")
	indexGo(t, e, "src/util.py", "def apply_discount(): pass")
	if err := e.IndexFile(ctx, "/other", path, []byte(content), 1, int64(len(content))); err != nil {
		t.Fatal(err)
	}
	model := embedding.Default()
	find := func() []conceptHit {
		t.Helper()
		p := semanticPool{projection: model.Project(model.Embed("apply discount")), limit: 10}
		hits, err := p.find(ctx, e.st.DB, "/wt", "go")
		if err != nil {
			t.Fatal(err)
		}
		return hits
	}
	if hits := find(); len(hits) != 2 || hits[0].result.Path != path || hits[0].result.fileHash != sha256hex([]byte(content)) {
		t.Fatalf("unexpected scope: %+v", hits)
	}
	for _, stmt := range []string{
		`UPDATE semantic_files SET documents=(SELECT documents FROM semantic_files WHERE worktree='/other' AND path='src/code.go') WHERE worktree='/wt' AND path='src/code.go'`,
		`UPDATE semantic_files SET documents=(SELECT documents FROM semantic_files WHERE worktree='/wt' AND path='src/util.go') WHERE worktree='/wt' AND path='src/code.go'`,
		`UPDATE semantic_files SET recipe='old' WHERE worktree='/wt' AND path='src/code.go'`,
	} {
		if _, err := e.st.DB.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		if hits := find(); len(hits) != 1 || hits[0].result.Name != "OtherOperation" {
			t.Fatalf("accepted stale document after %s: %v", stmt, hits)
		}
	}
}
