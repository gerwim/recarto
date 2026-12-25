package graph

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestModuleRequests(t *testing.T) {
	for _, tc := range []struct {
		file, request, dest string
		ok                  bool
	}{
		{"src/client.ts", "./extra.js", "src/extra.ts", true},
		{"src/client.ts", "./entry.jsx", "src/entry.tsx", true},
		{"src/client.ts", "./route", "src/route/index.tsx", true},
		{"src/client.ts", "./mod.part", "src/mod.part.js", true},
		{"src/client.ts", "../route/live.ts", "route/live.ts", true},
		{"src/client.ts", "./api/", "src/api.ts", false},
		{"src/client.ts", "./api/", "src/api/index.ts", true},
		{"src/client.ts", "./", "src/index.ts", true},
		{"src/client.ts", "../", "index.js", true},
		{"src/client.mts", "./module.mjs", "src/module.mts", true},
		{"src/client.cts", "./module.cjs", "src/module.cts", true},
		{"src/client.ts", "../../external", "../external.ts", false},
		{"src/client.ts", "@pkg/local", "src/local.ts", false},
		{"src/client.ts", "../mod", "mod.go", false},
		{"src/client.ts", "./types.d.ts", "src/types.d.ts", false},
	} {
		key := moduleRequest(tc.file, tc.request)
		if ok := key != "" && slices.Contains(moduleSpecifiers(tc.dest), key); ok != tc.ok {
			t.Errorf("%s imports %s resolved to %q, match %s = %t", tc.file, tc.request, key, tc.dest, ok)
		}
	}
}

// Only count links observable by a consumer of a high-confidence call edge.
func moduleLinks(t *testing.T, e *Engine, wt string) []string {
	t.Helper()
	var got []string
	err := scan(context.Background(), e.st.DB, `
SELECT f.path||':'||e.dst_name||' -> '||d.path||':'||n.name
 FROM edge_candidates c
 JOIN edges e ON e.id=c.edge_id
 JOIN files f ON f.id=e.file_id
 JOIN nodes n ON n.id=e.dst_node_id
 JOIN files d ON d.id=n.file_id
 WHERE f.worktree=? AND d.worktree=f.worktree AND e.kind='calls'
   AND c.method IN ('import','package') AND c.dst_node_id=n.id AND c.confidence>=0.8
 ORDER BY 1`, func(rows *sql.Rows) error {
		var link string
		if err := rows.Scan(&link); err != nil {
			return err
		}
		got = append(got, link)
		return nil
	}, wt)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestResolveModuleCalls(t *testing.T) {
	wt := t.TempDir()
	files := map[string]string{
		"lib/core.ts": `export function execute(x:number) { return x * 2 }
function code() { return 200 }
export {code as status}
export default function make(){return 1}`,
		"unrelated.ts":  `function start(){} function make(){} function code(){} function run(){} function execute(){}`,
		"lib/status.ts": `export {code as status} from './core'`,
		"lib/task/index.js": `const work = x=>x
module.exports=work`,
		"lib/types.ts": `export function virtual(x:string): string;`,
		"web/view.tsx": `import create, { execute as run, status } from '../lib/core.js'
import { status as indirect } from '../lib/status'
import { virtual } from '../lib/types'
import { execute as stub } from '../missing'
import { code } from '../lib/core'
export function view(){return [run(1), status(), create(), code(), indirect(), virtual("foo"), stub()]}`,
		"src/launcher.js": `const start = require('../lib/task')
function launch(){ return start(2) }`,
		"src/no-match.js": `const exec = require('../lib/core')
function wrong(){return exec()}`,
		"src/shadow.ts": `import { execute } from '../lib/core'
function local(execute: () => void){execute()}`,
	}
	for file, src := range files {
		writeBumped(t, wt, file, src)
	}
	e := fromScratch(t, wt)
	want := []string{
		"src/launcher.js:start -> lib/task/index.js:work",
		"web/view.tsx:create -> lib/core.ts:make",
		"web/view.tsx:run -> lib/core.ts:execute",
		"web/view.tsx:status -> lib/core.ts:code",
	}
	check := func(stage string) {
		t.Helper()
		if got := moduleLinks(t, e, wt); !slices.Equal(got, want) {
			t.Fatalf("%s: selected %v, want %v", stage, got, want)
		}
	}
	check("full")
	// The same names and exports in another checkout are independent.
	other := t.TempDir()
	writeBumped(t, other, "lib/core.ts", files["lib/core.ts"])
	writeBumped(t, other, "web/view.tsx", files["web/view.tsx"])
	if err := e.Reconcile(t.Context(), other, FSSource{Root: other}); err != nil {
		t.Fatal(err)
	}
	rel := "web/view.tsx"
	v := []byte(files[rel] + "\n")
	if err := e.ReindexFileIncremental(t.Context(), wt, rel, v, 1, int64(len(v))); err != nil {
		t.Fatal(err)
	}
	check("caller edited")
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check("full after editing")
	if got := moduleLinks(t, e, other); !slices.Equal(got, want[1:]) {
		t.Fatalf("other checkout: %v", got)
	}
}

// No declaration or local alias changes throughout the first four edits.
// Name-based incremental invalidation alone would retain the old binding.
func TestModuleChangesMatchFullIndex(t *testing.T) {
	wt := t.TempDir()
	const decl = "function encode(){} function decode(){} "
	const a = decl + "export {encode as transform}"
	const b = decl + "export {decode as transform}"
	const caller = "import {transform as go} from './codec'; function run(){go()}"
	writeBumped(t, wt, "app.ts", caller)
	writeBumped(t, wt, "codec.ts", a)
	writeBumped(t, wt, "near.ts", "function go(){}")
	e := fromScratch(t, wt)
	for _, tc := range []struct {
		file, content, want string
	}{
		{"codec.ts", b, "codec.ts:decode"},
		{"codec.ts", decl, ""},
		{"codec.ts", a, "codec.ts:encode"},
		{"codec/index.js", "const hidden=true", ""},
		{"codec/index.js", "", "codec.ts:encode"},
		{"codec.js", "const conflict = true", ""},
		{"codec.ts", "", ""},
		{"codec.js", b, "codec.js:decode"},
		{"app.ts", "function run(){go()}", ""},
		{"app.ts", caller, "codec.js:decode"},
		{"codec.js", "", ""},
		{"codec/index.ts", a, "codec/index.ts:encode"},
	} {
		if tc.content != "" {
			writeBumped(t, wt, tc.file, tc.content)
		} else if err := os.Remove(filepath.Join(wt, tc.file)); err != nil {
			t.Fatal(err)
		}
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		var want []string
		if tc.want != "" {
			want = []string{"app.ts:go -> " + tc.want}
		}
		if got := moduleLinks(t, e, wt); !slices.Equal(got, want) {
			t.Fatalf("after %s = %q: links %v, want %v", tc.file, tc.content, got, want)
		}
		got := resolveSignature(t, e, wt)
		fresh := resolveSignature(t, fromScratch(t, wt), wt)
		if got != fresh {
			t.Fatalf("after %s = %q: incremental\n%s\nfresh\n%s", tc.file, tc.content, got, fresh)
		}
		var violations int
		if err := e.st.DB.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 0 {
			t.Fatalf("broken references: %d, %v", violations, err)
		}
	}
}

func TestRefreshModuleBindingsPreservesGraph(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "bill.go", "package bill\nfunc Price() { adjust() }")
	writeBumped(t, wt, "calc.go", "package bill\nfunc adjust(){}")
	writeBumped(t, wt, "draw.ts", "import {plot as render} from './graph'; export function show(){render();render()}")
	writeBumped(t, wt, "graph.ts", "export function plot(){return 1}")
	writeBumped(t, wt, "demo.js", "import run from './test'; run()")
	writeBumped(t, wt, "test.ts", "export default function verify(){}")
	writeBumped(t, wt, "other.ts", "export const save = () => true")
	writeBumped(t, wt, "api.js", "export {save as submit} from './other'")
	writeBumped(t, wt, "app.ts", "import {submit} from './api'; function update(){submit()}")
	e := fromScratch(t, wt)
	want := resolveSignature(t, e, wt)
	if len(moduleLinks(t, e, wt)) != 5 {
		t.Fatal("missing initial calls")
	}
	if _, err := e.st.DB.Exec(`
  DELETE FROM edge_candidates WHERE method IN ('import','package');
  UPDATE edges SET dst_node_id=NULL WHERE id IN (SELECT edge_id FROM module_calls);
  DELETE FROM module_paths;
  DELETE FROM module_calls;
  DELETE FROM module_exports;
  DELETE FROM module_reexports;
  UPDATE files SET reparse=3;
  UPDATE files SET refresh_terms=2,source_rowid=NULL WHERE path='test.ts';
  UPDATE files SET reparse=1 WHERE path='demo.js';
  CREATE TRIGGER preserve_node BEFORE UPDATE ON nodes BEGIN SELECT RAISE(ABORT,'rewrote node'); END;
  CREATE TRIGGER keep_edges BEFORE DELETE ON edges BEGIN SELECT RAISE(ABORT,'removed edge'); END;
  CREATE TRIGGER keep_source BEFORE UPDATE OF source_rowid ON files WHEN old.path<>'test.ts'
     BEGIN SELECT RAISE(ABORT,'rewrote search data'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if got := resolveSignature(t, e, wt); got != want {
		t.Fatalf("refresh\n%s\nwant\n%s", got, want)
	}
	for _, q := range []string{
		`SELECT count(*) FROM files WHERE reparse OR refresh_terms OR source_rowid IS NULL`,
		`SELECT count(*) FROM graph_deltas`,
	} {
		var n int
		if err := e.st.DB.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s = %d, %v", q, n, err)
		}
	}
}

func TestGoPackageCallChanges(t *testing.T) {
	wt := t.TempDir()
	const caller = "package bill\nfunc Price() { adjust(); helper(); testOnly() }\nfunc helper(){}"
	const local = "package bill\nfunc adjust(){}"
	const same = "bill/price.go:helper -> bill/price.go:helper"
	const cross = "bill/price.go:adjust -> bill/rule.go:adjust"
	const test = "bill/rule_test.go:testOnly -> bill/rule_test.go:testOnly"
	for rel, src := range map[string]string{
		"bill/price.go":         caller,
		"bill/rule.go":          local,
		"else/rule.go":          local,
		"bill/rule_test.go":     "package bill\nfunc testOnly(){}\nfunc TestPrice(){ testOnly() }",
		"bill/external_test.go": "package bill_test\nfunc adjust(){}",
	} {
		writeBumped(t, wt, rel, src)
	}
	e := fromScratch(t, wt)
	check := func(stage string, want ...string) {
		t.Helper()
		links := moduleLinks(t, e, wt)
		if !slices.Equal(links, want) {
			t.Fatalf("%s: got %v want %v", stage, links, want)
		}
	}
	check("full", cross, same, test)
	other := t.TempDir()
	writeBumped(t, other, "bill/rule.go", local)
	if err := e.Reconcile(t.Context(), other, FSSource{Root: other}); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check("other checkout", cross, same, test)
	for _, tc := range []struct {
		file, src string
		match     bool
	}{
		{"rule.go", "package other\nfunc adjust(){}", false},
		{"rule.go", local, true},
		{"other_linux.go", "package bill\nvar adjust func()", false},
		{"other_linux.go", "package bill\nvar unrelated func()", true},
		{"other_linux.go", "package bill\nconst adjust = 3", false},
		{"other_linux.go", "package bill\nconst offset = 3", true},
		{"other_linux.go", "//go:build custom\n\n" + local, false},
		{"other_linux.go", "", true},
		{"price.go", "package bill\nfunc Price(adjust func()) { adjust(); helper() }\nfunc helper(){}", false},
		{"price.go", caller, true},
		{"rule.go", "package bill\nfunc adjust()", false},
		{"rule.go", local, true},
		{"rule.go", "", false},
	} {
		path := "bill/" + tc.file
		if tc.src == "" {
			if err := os.Remove(filepath.Join(wt, path)); err != nil {
				t.Fatal(err)
			}
		} else {
			writeBumped(t, wt, path, tc.src)
		}
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		if tc.match {
			check(path+"="+tc.src, cross, same, test)
		} else {
			check(path+"="+tc.src, same, test)
		}
		if got, fresh := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != fresh {
			t.Fatalf("%s=%s: incremental\n%s\nfresh\n%s", path, tc.src, got, fresh)
		}
	}
}

func TestModuleRefreshOnlyRevisitsAffectedFamilies(t *testing.T) {
	wt := t.TempDir()
	for file, src := range map[string]string{
		"worker.go": "package cli\nfunc main(){ start() }\nfunc start(){}",
		"runner.py": "from .init import ready\ndef launch(): ready()",
		"init.py":   "def ready(): pass",
		"web.js":    "import {show} from './app.js'; export function render(){show()}",
		"app.ts":    "export function show(){}",
	} {
		writeBumped(t, wt, file, src)
	}
	e := fromScratch(t, wt)
	want := moduleLinks(t, e, wt)
	if len(want) != 3 {
		t.Fatalf("missing initial calls %v", want)
	}
	for _, files := range [][]string{{"worker.go"}, {"init.py", "worker.go"}, {"app.ts"}} {
		// Recording a refresh of the supplier must update its existing
		// importers too. Put a sentinel on every unrelated module edge.
		q := `UPDATE edge_candidates SET method='sentinel' WHERE method IN ('import','package')`
		if _, err := e.st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if _, err := e.st.DB.Exec(`UPDATE files SET reparse=3 WHERE path=?`, file); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		got := moduleLinks(t, e, wt)
		if len(got) != len(files) {
			t.Fatalf("after %v resolved %v", files, got)
		}
		for _, file := range files {
			if !slices.ContainsFunc(got, func(link string) bool { return strings.Contains(link, " -> "+file+":") }) {
				t.Fatalf("refreshing %v missed %s in %v", files, file, got)
			}
		}
		if _, err := e.st.DB.Exec(`UPDATE edge_candidates SET method=CASE
    WHEN edge_id IN (SELECT e.id FROM edges e JOIN files f ON f.id=e.file_id WHERE f.language='go') THEN 'package'
    ELSE 'import' END WHERE method='sentinel'`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGoValuesUpgrade(t *testing.T) {
	for _, reason := range []parserRefresh{moduleRefresh, goValueRefresh} {
		e := newTestEngine(t)
		wt := t.TempDir()
		src := memSource{files: map[string]string{
			"values.go":  "package p\n// damaged prior parse\n",
			"control.go": "package p\nfunc use(){ _=new(Item) }\n",
		}}
		if err := e.Reconcile(t.Context(), wt, src); err != nil {
			t.Fatal(err)
		}
		const recovered = `package p
func bind(){ _=new("value") }
func later(){ use() }
`
		src.files["values.go"] = recovered
		if _, err := e.st.DB.Exec(`UPDATE files SET reparse=?`, reason); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.DB.Exec(`UPDATE files SET content_hash=?, size=? WHERE path='values.go';
   CREATE TRIGGER keep_control BEFORE UPDATE OF source_rowid ON files WHEN old.path='control.go'
   BEGIN SELECT RAISE(ABORT,'rewrote an ordinary allocation'); END;`, sha256hex([]byte(recovered)), len(recovered)); err != nil {
			t.Fatal(err)
		}
		if err := e.Reconcile(t.Context(), wt, src); err != nil {
			t.Fatal(err)
		}
		if got := moduleLinks(t, e, wt); !slices.Equal(got, []string{"values.go:use -> control.go:use"}) {
			t.Errorf("upgrade %d: calls %v", reason, got)
		}
		var pending int
		if err := e.st.DB.QueryRow(`select count(*) from files where reparse<>0`).Scan(&pending); err != nil || pending != 0 {
			t.Errorf("%d files still marked for parsing, %v", pending, err)
		}
	}
}
