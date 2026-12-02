package app

import (
	"context"
	"testing"

	"github.com/gerwim/recarto/internal/memory"
)

func seedFile(t *testing.T, a *App, worktree, path string) {
	t.Helper()
	_, err := a.Store.DB.ExecContext(context.Background(),
		`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
		 VALUES (?,?,?,?,?,?,?,?)`,
		path, worktree, path, "go", "h", 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
}

func seedNode(t *testing.T, a *App, fileID, name string) {
	t.Helper()
	_, err := a.Store.DB.ExecContext(context.Background(),
		`INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line)
		 VALUES (?,?,?,?,?,?,?,?,?,?)`,
		name, fileID, "func", name, name, "", 0, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
}

func TestGraphResolverDangling(t *testing.T) {
	a := newTestApp(t, "main")
	wt := a.Git.Worktree
	seedFile(t, a, wt, "present.go")
	seedNode(t, a, "present.go", "Foo")
	r := graphRefResolver{st: a.Store}

	refs := []memory.Ref{
		{Type: memory.RefFile, Value: "present.go"},
		{Type: memory.RefFile, Value: "absent.go"},
		{Type: memory.RefSymbol, Value: "Foo"},
		{Type: memory.RefSymbol, Value: "Bar"},
	}
	d, err := r.Dangling(context.Background(), wt, refs)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, x := range d {
		got[x.Value] = true
	}
	if !got["absent.go"] || !got["Bar"] || got["present.go"] || got["Foo"] {
		t.Fatalf("unexpected dangling set: %v", got)
	}
}

func TestGraphResolverDegradesWhenNoGraph(t *testing.T) {
	a := newTestApp(t, "main")
	r := graphRefResolver{st: a.Store}
	d, err := r.Dangling(context.Background(), "/empty-worktree", []memory.Ref{
		{Type: memory.RefFile, Value: "absent.go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 0 {
		t.Fatalf("no graph rows → nothing dangles, got %v", d)
	}
	_, indexed, err := r.ResolveRefs(context.Background(), "/empty-worktree", []memory.Ref{
		{Type: memory.RefFile, Value: "absent.go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if indexed {
		t.Fatalf("expected indexed=false for ungraphed worktree")
	}
}

func TestGraphResolverResolveRefsHashesAndOverloadDeterminism(t *testing.T) {
	a := newTestApp(t, "main")
	wt := a.Git.Worktree
	ctx := context.Background()

	_, err := a.Store.DB.ExecContext(ctx,
		`INSERT INTO files(id,worktree,path,language,content_hash,anchor_hash,mtime,size,last_indexed_at)
		 VALUES ('f1',?,'a.go','go','ch1','fh11111111111111',0,0,0),
		        ('f2',?,'b.go','go','ch2','fh22222222222222',0,0,0)`, wt, wt)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Store.DB.ExecContext(ctx,
		`INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line,body_hash)
		 VALUES ('n1','f1','method','Run','A.Run','',0,0,0,0,'bh11111111111111'),
		        ('n2','f2','method','Run','B.Run','',0,0,0,0,'bh22222222222222'),
		        ('n3','f2','method','Run','B.Run','',0,0,0,0,'bh33333333333333')`,
	)
	if err != nil {
		t.Fatal(err)
	}

	r := graphRefResolver{st: a.Store}

	// Narrowing to anchored file a.go selects only n1's hash.
	resA, indexed, err := r.ResolveRefs(ctx, wt, []memory.Ref{
		{Type: memory.RefFile, Value: "a.go"},
		{Type: memory.RefSymbol, Value: "Run"},
	})
	if err != nil || !indexed {
		t.Fatalf("ResolveRefs: indexed=%v err=%v", indexed, err)
	}
	if resA[0].Hash != "fh11111111111111" || resA[1].Hash != "bh11111111111111" {
		t.Fatalf("unexpected narrowed hashes: %+v", resA)
	}

	// Without an anchored file, all matching nodes combine deterministically without flapping.
	resAll1, _, err := r.ResolveRefs(ctx, wt, []memory.Ref{{Type: memory.RefSymbol, Value: "Run"}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		resAll2, _, err := r.ResolveRefs(ctx, wt, []memory.Ref{{Type: memory.RefSymbol, Value: "Run"}})
		if err != nil {
			t.Fatal(err)
		}
		if resAll2[0].Hash == "" || resAll2[0].Hash != resAll1[0].Hash {
			t.Fatalf("combined overload hash flapped: %q vs %q", resAll1[0].Hash, resAll2[0].Hash)
		}
	}
}
