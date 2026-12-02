package graph

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReconcileAndIncrementalUpdateBodyAndAnchorHashes(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	path := filepath.Join(wt, "a.go")

	lfSrc := []byte("package p\n\nfunc Foo() int {\n\treturn 1\n}\n")
	if err := os.WriteFile(path, lfSrc, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}

	var nodeID1, bodyHash1, anchorHash1, contentHash1 string
	var endByte1 int64
	if err := e.st.DB.QueryRow(`SELECT id, body_hash, end_byte FROM nodes WHERE name='Foo'`).Scan(&nodeID1, &bodyHash1, &endByte1); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DB.QueryRow(`SELECT anchor_hash, content_hash FROM files WHERE path='a.go'`).Scan(&anchorHash1, &contentHash1); err != nil {
		t.Fatal(err)
	}
	if len(bodyHash1) != 16 || len(anchorHash1) != 16 {
		t.Fatalf("unexpected hash lengths: body_hash=%q anchor_hash=%q", bodyHash1, anchorHash1)
	}

	// Changing only LF -> CRLF must update content_hash and byte spans while keeping
	// files.anchor_hash and nodes.body_hash identical.
	crlfSrc := []byte("package p\r\n\r\nfunc Foo() int {\r\n\treturn 1\r\n}\r\n")
	if err := e.ReindexFileIncremental(ctx, wt, "a.go", crlfSrc, 2, int64(len(crlfSrc))); err != nil {
		t.Fatal(err)
	}
	var nodeID2, bodyHash2, anchorHash2, contentHash2 string
	var endByte2 int64
	if err := e.st.DB.QueryRow(`SELECT id, body_hash, end_byte FROM nodes WHERE name='Foo'`).Scan(&nodeID2, &bodyHash2, &endByte2); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DB.QueryRow(`SELECT anchor_hash, content_hash FROM files WHERE path='a.go'`).Scan(&anchorHash2, &contentHash2); err != nil {
		t.Fatal(err)
	}
	if nodeID2 != nodeID1 {
		t.Fatalf("expected reused node id %q, got %q", nodeID1, nodeID2)
	}
	if bodyHash2 != bodyHash1 {
		t.Errorf("CRLF change altered body_hash: %q vs %q", bodyHash1, bodyHash2)
	}
	if anchorHash2 != anchorHash1 {
		t.Errorf("CRLF change altered anchor_hash: %q vs %q", anchorHash1, anchorHash2)
	}
	if contentHash2 == contentHash1 || endByte2 == endByte1 {
		t.Errorf("CRLF change did not update content_hash (%q==%q) or end_byte (%d==%d)", contentHash1, contentHash2, endByte1, endByte2)
	}

	// Editing Foo's body without renaming keeps its node id and must update body_hash and anchor_hash.
	editedSrc := []byte("package p\n\nfunc Foo() int {\n\treturn 2\n}\n")
	if err := e.ReindexFileIncremental(ctx, wt, "a.go", editedSrc, 3, int64(len(editedSrc))); err != nil {
		t.Fatal(err)
	}
	var nodeID3, bodyHash3, anchorHash3 string
	if err := e.st.DB.QueryRow(`SELECT id, body_hash FROM nodes WHERE name='Foo'`).Scan(&nodeID3, &bodyHash3); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DB.QueryRow(`SELECT anchor_hash FROM files WHERE path='a.go'`).Scan(&anchorHash3); err != nil {
		t.Fatal(err)
	}
	if nodeID3 != nodeID1 {
		t.Fatalf("expected reused node id %q on body edit, got %q", nodeID1, nodeID3)
	}
	if bodyHash3 == bodyHash1 {
		t.Errorf("logic edit did not update reused node's body_hash (%q)", bodyHash3)
	}
	if anchorHash3 == anchorHash1 {
		t.Errorf("logic edit did not update files.anchor_hash (%q)", anchorHash3)
	}
}
