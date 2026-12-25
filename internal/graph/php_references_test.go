package graph

import (
	"fmt"
	"slices"
	"testing"
)

func checkPHPReferences(t *testing.T, e *Engine, wt string, want ...string) {
	t.Helper()
	rows, err := e.st.DB.Query(`SELECT e.kind, e.dst_name, coalesce(n.qualified_name,'-'), coalesce(tf.worktree,sf.worktree)
 FROM files sf JOIN edges e ON e.file_id=sf.id
 LEFT JOIN nodes n ON n.id=e.dst_node_id LEFT JOIN files tf ON tf.id=n.file_id
 WHERE sf.worktree=? AND sf.path='app.php' AND e.kind IN ('imports','extends','implements','annotates')
 ORDER BY e.start_byte`, wt)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var kind, name, target, tree string
		if err := rows.Scan(&kind, &name, &target, &tree); err != nil {
			t.Fatal(err)
		}
		if tree != wt {
			t.Fatalf("%s resolved outside worktree", target)
		}
		got = append(got, fmt.Sprintf("%s %s %s", kind, name, target))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("references\ngot  %q\nwant %q", got, want)
	}
}

func TestPHPQualifiedReferences(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "types.php", `<?php namespace Vendor\Package;
 class Base {}
 interface Readable {}
 trait Tools {}
 class Label {}
 function load() {}
 class load {}`)
	writeBumped(t, wt, "app.php", `<?php namespace App;
 use Vendor\Package\{Base as ParentClass, Readable, Tools as Nested, function load as fetch, const Label};
 use Vendor\Package as P;
 use Missing\Exception;
 #[P\Label]
 class C extends parentclass implements Readable {
   use Nested;
 }
 class D extends \Vendor\Package\Base {}
 class E extends Exception {}
 class F extends namespace\Base {}
 class Base {}
 class Tools {}
 class Label {}
 class ExceptionLookalike {}
 `)
	writeBumped(t, wt, "a.php", `<?php namespace Other;
 interface Readable {} class Base {} class Exception {} class ParentClass {} trait Nested {} class Label {}
 `)
	e := fromScratch(t, wt)
	checkPHPReferences(t, e, wt,
		"imports Base Vendor.Package.Base", "imports Readable Vendor.Package.Readable", "imports Tools Vendor.Package.Tools",
		"imports load Vendor.Package.load", "imports Label -", "imports Package -", "imports Exception -",
		"annotates Label Vendor.Package.Label", "extends parentclass Vendor.Package.Base",
		"implements Readable Vendor.Package.Readable", "extends Nested Vendor.Package.Tools",
		"extends Base Vendor.Package.Base", "extends Exception -", "extends Base App.Base")
	var kind string
	if err := e.st.DB.QueryRow(`SELECT n.kind FROM edges e JOIN nodes n ON e.dst_node_id=n.id
 WHERE e.dst_name='load' AND e.kind='imports'`).Scan(&kind); err != nil || kind != "function" {
		t.Fatalf("function and class share a name, got %q, err %v", kind, err)
	}
}

func TestPHPNamespaceBlocks(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "app.php", `<?php
 namespace First { use A\Reader as R; class X implements R {} }
 namespace Second { use B\Reader as R; class Y implements R {} }
 namespace First { class Z implements R {} }
 namespace { class GlobalReader implements \B\Reader {} }
 `)
	writeBumped(t, wt, "A.php", "<?php namespace A; interface Reader {}")
	writeBumped(t, wt, "B.php", "<?php namespace B; interface Reader {}")
	checkPHPReferences(t, fromScratch(t, wt), wt,
		"imports Reader A.Reader", "implements R A.Reader",
		"imports Reader B.Reader", "implements R B.Reader", "implements R -", "implements Reader B.Reader")
}

func TestPHPReferenceEdits(t *testing.T) {
	wt, other := t.TempDir(), t.TempDir()
	const use = `<?php namespace Client;
 use Api\Reader as Base;
 class Stream extends Base { function show(){ $this->read(); } }`
	const def = `<?php namespace Api; class Reader { function read(){} }`
	writeBumped(t, wt, "app.php", use)
	writeBumped(t, wt, "extra.php", "<?php namespace Wrong; class Reader {}")
	e := fromScratch(t, wt)
	writeBumped(t, other, "app.php", use)
	writeBumped(t, other, "types.php", def)
	if err := e.Reconcile(t.Context(), other, FSSource{Root: other}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ file, text, target string }{
		{"types.php", def, "Api.Reader"},
		{"types.php", "<?php namespace Alt; class Reader {}", "-"},
		{"types.php", "<?php namespace API; class READER {}", "API.READER"},
		{"alias.php", def, "-"},
		{"types.php", "<?php", "Api.Reader"},
		{"app.php", `<?php use Wrong\Reader as Base; class Stream extends Base {}`, "Wrong.Reader"},
	} {
		writeBumped(t, wt, step.file, step.text)
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		checkPHPReferences(t, e, wt, "imports Reader "+step.target, "extends Base "+step.target)
		checkPHPReferences(t, e, other, "imports Reader Api.Reader", "extends Base Api.Reader")
		if got, want := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != want {
			t.Fatalf("edit %q: incremental\n%s\nclean\n%s", step.text, got, want)
		}
	}
}

func TestPHPImportedPropertyCalls(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "contracts.php", `<?php namespace Contracts;
 interface Factory {}
 class Other implements Factory { function request(){} }
 class Callbacks { function lookup(){} }
 `)
	writeBumped(t, wt, "api.php", `<?php namespace Api;
 class Base { function invoke(){} }
 class Factory extends Base { private $send; function send(){} }
 class Client { private $submit; function submit(){} }
 `)
	writeBumped(t, wt, "app.php", `<?php namespace App;
 use Api\{Factory, Client as Web};
 use Missing\Callbacks;
 class Controller {
   private ?Factory $factory;
   function run(Web $client, Callbacks $callbacks){
     $this->factory->send();
     $this->factory?->invoke();
     $this->factory->request();
     $client->submit();
     $callbacks->lookup();
   }
 }
 `)
	e := fromScratch(t, wt)
	check := func(want ...string) {
		t.Helper()
		rows, err := e.st.DB.Query(`SELECT e.dst_name,coalesce(n.qualified_name,'-')
   FROM files f JOIN edges e ON e.file_id=f.id
   LEFT JOIN edge_candidates c ON c.edge_id=e.id LEFT JOIN nodes n ON c.dst_node_id=n.id
   WHERE f.path='app.php' AND e.kind='calls' ORDER BY e.start_byte,n.qualified_name`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var got []string
		for rows.Next() {
			var name, target string
			if err := rows.Scan(&name, &target); err != nil {
				t.Fatal(err)
			}
			got = append(got, name+" "+target)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("calls\ngot  %v\nwant %v", got, want)
		}
	}
	check("send Api.Factory.send", "invoke Api.Base.invoke", "request -", "submit Api.Client.submit", "lookup -")
	writeBumped(t, wt, "api.php", `<?php namespace Api;
 class Base { function invoke(){} }
 class Factory { function send(){} }
 class Client { function submit(){} }
 `)
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check("send Api.Factory.send", "invoke -", "request -", "submit Api.Client.submit", "lookup -")
	if got, want := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != want {
		t.Fatalf("incremental\n%s\nclean\n%s", got, want)
	}
}
