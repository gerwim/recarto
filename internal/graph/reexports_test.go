package graph

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestExplicitReexports(t *testing.T) {
	wt := t.TempDir()
	for file, src := range map[string]string{
		"api/index.ts": `export {encode as pack, unpack, default as status} from './wire.js'
import {send as emit} from './network'
export {emit as notify}
export type {virtual} from './types'
export * from './wild'
export {shadow as ignored} from 'external'`,
		"api/wire.ts": `export function encode() {}
export const unpack = () => true
export default function ready() {}`,
		"api/network.js":   "export function send() {}",
		"api/types.ts":     "export function virtual() {}",
		"api/wild.ts":      "export function wild() {}",
		"other/wire.js":    "export function pack() {} export function unpack() {} export function notify() {}",
		"other/network.js": "export function send() {}",
		"app.tsx": `import {pack, unpack as read, status, notify, virtual, wild, ignored} from './api'
export function run() { return [pack(), read(), status(), notify(), virtual(), wild(), ignored()] }
function shadow(pack: () => void) { pack() }`,
	} {
		writeBumped(t, wt, file, src)
	}
	e := fromScratch(t, wt)
	want := []string{
		"app.tsx:notify -> api/network.js:send",
		"app.tsx:pack -> api/wire.ts:encode",
		"app.tsx:read -> api/wire.ts:unpack",
		"app.tsx:status -> api/wire.ts:ready",
	}
	if got := moduleLinks(t, e, wt); !slices.Equal(got, want) {
		t.Errorf("selected %v, want %v", got, want)
	}
}

func TestReexportRefreshPreservesGraph(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "app.js", "import {notify, send} from './api'; function run(){notify(); send()}")
	writeBumped(t, wt, "api.js", "export function send(){}; export {send} from './wire'; export {send as notify} from './wire'")
	writeBumped(t, wt, "wire.js", "export function send(){}")
	writeBumped(t, wt, "direct.js", "import {send} from './wire'; function publish(){send()}")
	e := fromScratch(t, wt)
	want := resolveSignature(t, e, wt)
	// v59 ignored 'export ... from', including the conflicting 'send'
	// export. It also had no binding for 'notify'.
	if _, err := e.st.DB.Exec(`
  DELETE FROM edge_candidates WHERE method='import' AND edge_id IN
    (SELECT e.id FROM edges e JOIN files f ON f.id=e.file_id WHERE f.path='app.js');
  UPDATE edges SET dst_node_id=NULL WHERE id IN (SELECT edge_id FROM module_calls)
    AND file_id IN (SELECT id FROM files WHERE path='app.js');
  DELETE FROM module_reexports;
  INSERT INTO module_exports(file_id,name,node_id)
    SELECT n.file_id,n.name,n.id FROM nodes n JOIN files f ON f.id=n.file_id WHERE f.path='api.js';
  UPDATE files SET reparse=7;
  CREATE TRIGGER preserve_node BEFORE UPDATE ON nodes BEGIN SELECT RAISE(ABORT,'rewrote node'); END;
  CREATE TRIGGER keep_edges BEFORE DELETE ON edges BEGIN SELECT RAISE(ABORT,'removed edge'); END;
  CREATE TRIGGER keep_direct BEFORE DELETE ON edge_candidates
    WHEN old.edge_id IN (SELECT e.id FROM edges e JOIN files f ON f.id=e.file_id WHERE f.path='direct.js')
    BEGIN SELECT RAISE(ABORT,'revisited unaffected binding'); END;
  CREATE TRIGGER keep_source BEFORE UPDATE OF source_rowid ON files BEGIN SELECT RAISE(ABORT,'rewrote source'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if got := resolveSignature(t, e, wt); got != want {
		t.Errorf("refresh\n%s\nwant\n%s", got, want)
	}
	var n int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM files WHERE reparse OR refresh_terms`).Scan(&n); err != nil || n != 0 {
		t.Errorf("pending files = %d, %v", n, err)
	}
}

func TestReexportEditsMatchFullIndex(t *testing.T) {
	wt := t.TempDir()
	const decl = "function encode(){} function decode(){} "
	const a = decl + "export {encode as transform}"
	const b = decl + "export {decode as transform}"
	const bridge = "export {transform as publicName} from './target'"
	writeBumped(t, wt, "app.ts", "import {publicName as work} from './api'; function run(){work()}")
	writeBumped(t, wt, "api/index.ts", bridge)
	writeBumped(t, wt, "api/target.ts", a)
	writeBumped(t, wt, "inner.ts", "export {transform as alias} from './api/target'")
	writeBumped(t, wt, "outer.ts", "export {alias as renamed} from './inner'")
	writeBumped(t, wt, "forward.ts", "export {renamed} from './outer'")
	writeBumped(t, wt, "extra.ts", "export {renamed} from './forward'")
	writeBumped(t, wt, "unrelated.ts", "export function work(){}")
	e := fromScratch(t, wt)
	other := t.TempDir()
	writeBumped(t, other, "api/target.ts", b)
	writeBumped(t, other, "api/index.ts", bridge)
	writeBumped(t, other, "app.ts", "import {publicName as work} from './api'; function run(){work()}")
	if err := e.Reconcile(t.Context(), other, FSSource{Root: other}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ file, content, want string }{
		{"api/target.ts", b, "api/target.ts:decode"},
		{"api/target.ts", decl, ""},
		{"api/target.ts", a, "api/target.ts:encode"},
		{"api/target.js", "export const collision=true", ""},
		{"api/target.js", "", "api/target.ts:encode"},
		{"api/target.ts", "", ""},
		{"api/target/index.js", b, "api/target/index.js:decode"},
		{"api.ts", "export function other() {}", ""},
		{"api.ts", "", "api/target/index.js:decode"},
		{"api/index.ts", "export {transform as publicName} from './missing'", ""},
		{"api/index.ts", "export {publicName} from './index'", ""},
		{"api/index.ts", "export {work as publicName} from '../unrelated'", "unrelated.ts:work"},
		{"api/index.ts", "export {renamed as publicName} from '../outer'", "api/target/index.js:decode"},
		{"api/target/index.js", a, "api/target/index.js:encode"},
		{"inner.ts", "export {renamed as alias} from './outer'", ""},
		{"inner.ts", "export {transform as alias} from './api/target'", "api/target/index.js:encode"},
		{"inner.js", "export function alias(){}", ""},
		{"inner.js", "", "api/target/index.js:encode"},
		{"api/index.ts", "export {renamed as publicName} from '../extra'", ""}, // five forwards
		{"api/index.ts", "export {renamed as publicName} from '../forward'", "api/target/index.js:encode"},
		{"api/target/index.js", b, "api/target/index.js:decode"},
		{"api/index.ts", bridge, "api/target/index.js:decode"},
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
			want = []string{"app.ts:work -> " + tc.want}
		}
		if got := moduleLinks(t, e, wt); !slices.Equal(got, want) {
			t.Fatalf("after %s = %q: links %v, want %v", tc.file, tc.content, got, want)
		}
		if tc.want == "" {
			var n int
			if err := e.st.DB.QueryRow(`SELECT count(*) FROM files f JOIN edges e ON e.file_id=f.id
WHERE f.worktree=? AND f.path='app.ts' AND e.kind='calls' AND e.dst_node_id IS NOT NULL`, wt).Scan(&n); err != nil || n != 0 {
				t.Fatalf("after %s = %q: selected a lookalike, count %d, err %v", tc.file, tc.content, n, err)
			}
		}
		if got, fresh := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != fresh {
			t.Fatalf("after %s: incremental\n%s\nfresh\n%s", tc.file, got, fresh)
		}
		if got := moduleLinks(t, e, other); !slices.Equal(got, []string{"app.ts:work -> api/target.ts:decode"}) {
			t.Fatalf("other worktree changed: %v", got)
		}
	}
}
