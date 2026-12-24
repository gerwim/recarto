package graph

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebQualifiedBases(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t)
	wt := t.TempDir()
	const types = "namespace Lib { export class Base {} export interface Read<T> {} }"
	writeFile(t, wt, "lib.ts", types)
	writeFile(t, wt, "other.ts", "namespace Lib { export class Remote {} }")
	writeFile(t, wt, "app.ts", "class Base {}\ninterface Read<T> {}\nclass Example extends Lib.Base implements Lib.Read<number> {}\nclass Local extends Base {}")
	writeFile(t, wt, "client.js", "class Remote {}\nclass External extends sdk.Remote {}\nclass Widget extends Lib.Remote {}\nclass Dynamic extends make().Base {}")
	check := func(exists bool) {
		t.Helper()
		for _, tc := range []struct{ symbol, kind, qual, path string }{
			{"Example", "extends", "Lib.Base", "lib.ts"},
			{"Example", "implements", "Lib.Read", "lib.ts"},
			{"Local", "extends", "Base", "app.ts"},
			{"Widget", "extends", "Lib.Remote", "other.ts"},
			{"External", "extends", "sdk.Remote", ""},
			{"Dynamic", "extends", "", ""},
		} {
			if !exists && tc.path == "lib.ts" {
				tc.path = ""
			}
			all, err := e.Implementations(ctx, wt, tc.symbol, "up", 5)
			if err != nil {
				t.Fatal(err)
			}
			seen := 0
			for _, r := range all {
				if r.Relation == tc.kind {
					seen++
					if r.Path != tc.path || r.QualifiedName != tc.qual || (r.Match == "name") != (tc.path == "") {
						t.Errorf("%s %s => %q in %q (%q), want %q in %q", tc.symbol, tc.kind, r.QualifiedName, r.Path, r.Match, tc.qual, tc.path)
					}
				}
			}
			if seen != 1 {
				t.Errorf("%s %s: %d relations in %+v", tc.symbol, tc.kind, seen, all)
			}
		}
	}
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check(true)
	writeFile(t, wt, "lib.ts", "namespace Away { export class Base {} export interface Read<T> {} }")
	reindexFile(t, e, wt, "lib.ts")
	check(false)
	writeFile(t, wt, "lib.ts", types)
	reindexFile(t, e, wt, "lib.ts")
	check(true)
}

func TestWebQualifiedBaseRefresh(t *testing.T) {
	for _, reason := range []parserRefresh{webBaseRefresh, reexportRefresh, moduleRefresh} {
		t.Run(fmt.Sprint(reason), func(t *testing.T) {
			e, wt := indexedWorktree(t, map[string][]byte{
				"base.ts":  []byte("namespace Core { export class Base {} }"),
				"ui.ts":    []byte("class Base {} class App extends Core.Base {} export {run} from './app'"),
				"app.ts":   []byte("export function run(){}\nexport class Worker { read() { return 1 } }"),
				"api.ts":   []byte("export * as Services from './app'"),
				"other.ts": []byte("class Other extends Base {}"),
				"user.ts":  []byte("import { Services as S } from './api'\nclass Worker {} class Client extends S.Worker { read() { return super.read() } }"),
			})
			expected := resolveSignature(t, e, wt)
			if _, err := e.st.DB.Exec("UPDATE files SET reparse=?", reason); err != nil {
				t.Fatal(err)
			}
			if _, err := e.st.DB.Exec(`
 UPDATE edges SET dst_recv='',syntax='',dst_node_id=(SELECT id FROM nodes WHERE qualified_name=edges.dst_name AND file_id=edges.file_id)
   WHERE syntax IN ('qualified_type','module_base');
 DELETE FROM module_bases;
 DELETE FROM module_members;
 DELETE FROM module_reexports WHERE target='*' OR (SELECT max(reparse) FROM files)<>9;
 CREATE TRIGGER unchanged BEFORE UPDATE ON nodes
  BEGIN SELECT RAISE(ABORT,'rewriting unchanged class'); END;
 CREATE TRIGGER retained BEFORE DELETE ON edges
  BEGIN SELECT RAISE(ABORT,'replacing unchanged edge'); END;`); err != nil {
				t.Fatal(err)
			}
			if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
				t.Fatal(err)
			}
			if got := resolveSignature(t, e, wt); got != expected {
				t.Errorf("refresh\n%s\nwant\n%s", got, expected)
			}
			for _, q := range []string{
				"SELECT count(*) FROM files WHERE reparse<>0", "SELECT count(*) FROM graph_deltas",
				"SELECT count(*)<>1 FROM edges WHERE syntax='qualified_type' AND dst_recv='Core' AND dst_node_id IN (SELECT id FROM nodes WHERE qualified_name='Core.Base')",
				"SELECT count(*)<>1 FROM module_reexports WHERE name='run'",
				"SELECT count(*)<>1 FROM module_bases WHERE namespace='Services'",
				"SELECT count(*)<>1 FROM module_members WHERE name='Worker'",
				"SELECT count(*)<>1 FROM edges WHERE syntax='module_base' AND dst_recv='S' AND dst_node_id IN (SELECT id FROM nodes WHERE file_id IN (SELECT id FROM files WHERE path='app.ts'))",
			} {
				var n int
				if err := e.st.DB.QueryRow(q).Scan(&n); err != nil || n != 0 {
					t.Errorf("%s: %d (%v)", q, n, err)
				}
			}
		})
	}
}

// A namespace may come from a direct import, a different file that
// publishes a namespace, a self re-export or an exported TypeScript namespace.
func TestWebImportedBases(t *testing.T) {
	ctx, wt := t.Context(), t.TempDir()
	const types = `export interface Job {}
export class Service {}
class Hidden {}
export * as Protocol from "./wire.js"
export namespace UI { export class View {} class Private {} }`
	writeBumped(t, wt, "svc/wire.ts", types)
	writeBumped(t, wt, "svc/api.ts", `export * as Network from "./wire.js"`)
	writeBumped(t, wt, "svc/alt.ts", `export class Service {}`)
	writeBumped(t, wt, "app.ts", `import {Protocol as P, UI} from "./svc/wire.js"
import {Network} from "./svc/api"
import * as Transport from "./svc/wire.js"
interface Local extends P.Job {}
class Client extends Transport.Service {}
class Invalid extends Transport.Job {}
class Proxy extends Network.Service {}
class Display extends UI.View {}
class NoHidden extends Transport.Hidden {}
class NoPrivate extends UI.Private {}
class Missing extends P.Unsupported {}
function scoped(Transport: any) { class Shadow extends Transport.Service {} return Shadow }`)
	writeBumped(t, wt, "decoy.ts", `class Service {} class Job {} class View {} class Private {} class Hidden {}
namespace P {export interface Unsupported {}}
namespace Transport {export class Service {} export class Hidden {}}`)
	e := fromScratch(t, wt)
	check := func(direct, proxy string) {
		t.Helper()
		for name, path := range map[string]string{"Local": direct, "Client": direct, "Proxy": proxy, "Display": direct, "NoPrivate": "", "NoHidden": "", "Missing": "", "Shadow": "", "Invalid": ""} {
			var target string
			err := e.st.DB.QueryRow(`SELECT coalesce(f.path,'') FROM edges e JOIN nodes src ON src.id=e.src_node_id
    LEFT JOIN nodes dst ON dst.id=e.dst_node_id LEFT JOIN files f ON f.id=dst.file_id
    WHERE src.name=? AND e.kind='extends'`, name).Scan(&target)
			if err != nil || target != path {
				t.Errorf("%s: got %q (%v), want %q", name, target, err, path)
			}
		}
	}
	check("svc/wire.ts", "svc/wire.ts")
	writeBumped(t, wt, "svc/api.ts", `export * as Network from "./alt"`)
	reindexFile(t, e, wt, "svc/api.ts")
	check("svc/wire.ts", "svc/alt.ts")
	// Another file provides the same module key, even though it has no exports.
	writeBumped(t, wt, "svc/wire.js", "const hidden=0")
	reindexFile(t, e, wt, "svc/wire.js")
	check("", "svc/alt.ts")
	if err := os.Remove(filepath.Join(wt, "svc", "wire.js")); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check("svc/wire.ts", "svc/alt.ts")
	writeBumped(t, wt, "svc/wire.ts", strings.ReplaceAll(strings.ReplaceAll(types, `export * as Protocol from "./wire.js"`, ""), "export ", ""))
	reindexFile(t, e, wt, "svc/wire.ts")
	check("", "svc/alt.ts")
	if got, want := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != want {
		t.Errorf("incremental\n%s\nwant\n%s", got, want)
	}
}

// A small Go subtree can receive its own method migration while a large
// script project is refreshing export metadata. Neither changes the targets
// of existing calls in other languages.
func TestMixedModuleUpgrade(t *testing.T) {
	files := map[string][]byte{
		"open.go":  []byte("package files\ntype File struct{}\nfunc Open()(File,error){return File{},nil}\nfunc(File) Read(){}"),
		"main.go":  []byte("package files\nfunc use(){ f,_:=Open();f.Read() }"),
		"ui.ts":    []byte("import * as C from './c0'\nclass View extends C.Widget0 {}"),
		"other.py": []byte("def run(): pass\ndef start(): run()\n"),
	}
	for i := range maxIncrementalDirty {
		files[fmt.Sprintf("c%d.ts", i)] = fmt.Appendf(nil, "export class Widget%d {}", i)
	}
	e, wt := indexedWorktree(t, files)
	expected := resolveSignature(t, e, wt)
	if _, err := e.st.DB.Exec(`
 DELETE FROM module_members WHERE file_id IN (SELECT id FROM files WHERE language='typescript');
 DELETE FROM module_bases;
 DELETE FROM call_results;
 UPDATE edges SET syntax='',dst_recv='',dst_node_id=NULL WHERE syntax='module_base';
 UPDATE edges SET syntax='',dst_node_id=NULL WHERE syntax='result';
 DELETE FROM edge_candidates WHERE edge_id IN (SELECT e.id FROM edges e JOIN files f ON f.id=e.file_id WHERE f.language='go');
 UPDATE nodes SET dispatch='',result_type='' WHERE file_id IN (SELECT id FROM files WHERE language='go');
 UPDATE files SET reparse=9 WHERE language='typescript';
 UPDATE files SET reparse=8,go_package='' WHERE language='go';
 CREATE TRIGGER unchanged BEFORE DELETE ON edge_candidates
  WHEN old.edge_id IN (SELECT e.id FROM edges e JOIN files f ON f.id=e.file_id WHERE f.language='python')
  BEGIN SELECT RAISE(ABORT,'rewriting unrelated calls'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if got := resolveSignature(t, e, wt); got != expected {
		t.Fatal("mixed upgrade did not match clean resolution")
	}
}

func TestWebBaseRefreshDropsObsoleteDispatch(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "types.ts", "interface Runner { start(): void }")
	writeBumped(t, wt, "job.ts", "import * as Remote from 'external'\nclass Job implements Remote.Runner { start(){} }")
	writeBumped(t, wt, "use.ts", "function run(r:Runner){r.start()}")
	e := fromScratch(t, wt)
	expected := resolveSignature(t, e, wt)
	check := func(want int) {
		t.Helper()
		var n int
		err := e.st.DB.QueryRow(`SELECT count(*) FROM edge_candidates c JOIN nodes n ON n.id=c.dst_node_id
 WHERE n.qualified_name='Job.start' AND c.method='iface'`).Scan(&n)
		if err != nil || n != want {
			t.Fatalf("possible dispatch count %d want %d (%v)", n, want, err)
		}
	}
	check(0)
	if _, err := e.st.DB.Exec("UPDATE edges SET syntax='',dst_recv='' WHERE syntax='module_base'"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := e.Resolve(ctx, wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err := e.st.DB.Exec("UPDATE files SET reparse=9"); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check(0)
	if actual := resolveSignature(t, e, wt); actual != expected {
		t.Errorf("upgrade\n%s\nwant\n%s", actual, expected)
	}
}
