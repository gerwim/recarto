package parse

import (
	"maps"
	"slices"
	"testing"
)

func TestWebModuleExplicitCalls(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, path := range []string{"task.mjs", "task.cjs", "task.jsx", "task.ts", "task.tsx", "task.mts", "task.cts"} {
		lang, ok := LangForExt(path)
		if !ok {
			t.Errorf("%s: no language", path)
			continue
		}
		src := `
import invoke, { marshal as encode, check } from "../bridge.js"
import * as other from "../service.js"
import { default as kick } from "./kick"
const fold = require("./combine")
export function run(x) { return invoke(encode(check(x))) + fold(x) + kick(x) }
export const go = () => other.invoke(), step = function() { return new invoke() }
export { step as start }
export default function core() { return go() }
`
		res, err := r.ParseFile(lang, path, []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		var imports []string
		for _, c := range res.Imported {
			e := res.Edges[c.Edge]
			if e.Kind != "calls" || e.Recv != "" || e.Syntax != "" {
				t.Fatalf("%s: not a direct call: %+v", path, e)
			}
			imports = append(imports, e.DstName+" "+c.Module+" "+c.Name)
		}
		slices.Sort(imports)
		want := []string{"check ../bridge.js check", "encode ../bridge.js marshal", "fold ./combine module.exports", "invoke ../bridge.js default", "kick ./kick default"}
		if !slices.Equal(imports, want) {
			t.Errorf("%s: imported calls %v, want %v", path, imports, want)
		}
		exports := map[string]string{}
		for _, x := range res.Exports {
			s := res.Symbols[x.Symbol]
			if s.Kind != "function" {
				t.Fatalf("export %s: %v", x.Name, s)
			}
			exports[x.Name] = s.Name
		}
		if !maps.Equal(exports, map[string]string{"default": "core", "go": "go", "run": "run", "start": "step", "step": "step"}) {
			t.Errorf("%s: exports %v", path, exports)
		}
	}
}

func TestWebModuleShadowing(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, src := range []string{
		"function run(call) { call() }",
		"function run({a:call = noop}) { call() }",
		"function run([call]) { call() }",
		"function run(...call) { call() }",
		"const x = call => call()",
		"function run() { const call = choose(); call() }",
		"function run() { function call() {} call() }",
		"function run() { let {call} = choose(); call() }",
		"function run() { let {call = noop} = choose(); call() }",
		"function run() { try {} catch (call) { call() } }",
		"const x = function call() { call() }",
		"for (const call of xs) { call() }",
		"call = other; call()",
		"({fn:call} = deps); call()",
		"call ||= other; call()",
		"call++; call()",
		"namespace Other { import call = Lib.invoke; call() }",
		"namespace Other { enum call { V } call() }",
		"function run(call?: () => void) {call()}",
		"function run(call: () => void) {call()}",
		"other.call(); new call();",
		"call(); broken(;",
	} {
		res, err := r.ParseFile("typescript", "task.ts", []byte("import {call} from './api';\n"+src))
		if err != nil || len(res.Imported) != 0 {
			t.Errorf("%s: %v %v", src, res.Imported, err)
		}
	}
}

func TestWebModuleRequiresExplicitEvidence(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, src := range []string{
		"import type { call } from './api'; call()",
		"import { type call } from './api'; call()",
		"import call from 'external'; call()",
		"import call from '/absolute'; call()",
		"import call from './api?type=raw'; call()",
		"import call from './api%2fx'; call()",
		"import * as call from './api'; call()",
		"import require from './loader'; const call = require('./api'); call()",
		"import * as require from './loader'; const call = require('./api'); call()",
		"function use(require) { const call = require('./api'); call() }",
		"const require = loader; const call = require('./api'); call()",
		"const call = require('./api', options); call()",
		"call(); const call = require('./api')",
		"const call = require(path); call()",
		"let call = require('./api'); call()",
		"const call = import('./api'); call()",
		"function call(){} export {call} from './other'",
		"let call = () => {}; export {call}",
		"function call() {} export type {call}",
		"export declare function call(): void",
		"function call() {} export { call }; call = other",
		"function call() {} export { call, call }",
		"function call() {} var call = other; module.exports=call",
		"function call() {} module.exports=call; module.exports=other",
		"function call() {} module.exports=call; module['exports']=other",
		"function call() {} if (enabled) module.exports=call",
		"function call() {} const module = {}; module.exports=call",
		"function call() {} import module from './local'; module.exports=call",
	} {
		res, err := r.ParseFile("typescript", "x.ts", []byte(src))
		if err != nil || len(res.Exports)+len(res.Imported) > 0 {
			t.Errorf("%s: exports %v calls %v err %v", src, res.Exports, res.Imported, err)
		}
	}
}

func TestWebModuleExportUsesConcreteBody(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, tc := range []struct{ path, src, name string }{
		{"x.ts", "export function call(x:string): string;\nexport function call(x:any){return x}", "call"},
		{"x.js", "function call(x) {return x}; export default call", "default"},
		{"x.js", "function call(x) {return x}; export {call as default}", "default"},
		{"x.js", "const call = x => x; module.exports = call", "module.exports"},
		{"x.js", "function call(){} function nested(call){} module.exports = call", "module.exports"},
		{"x.ts", "function call() {} function f() {function call() {}} export {call as run}", "run"},
	} {
		lang, _ := LangForExt(tc.path)
		res, err := r.ParseFile(lang, tc.path, []byte(tc.src))
		if err != nil || len(res.Exports) != 1 || res.Exports[0].Name != tc.name {
			t.Errorf("%s: %v %v", tc.src, res.Exports, err)
			continue
		}
		s := res.Symbols[res.Exports[0].Symbol]
		if s.Name != "call" || s.NameLine != res.Symbols[len(res.Symbols)-1].NameLine || s.LocalEnd != 0 {
			t.Errorf("%s: matched %v", tc.src, s)
		}
	}
}

func TestWebModuleLocalShadowsStayLocal(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, body := range []string{
		"function f(run: () => void) { return () => run() }",
		"function f({run}: Handler) { run() }",
		"const f = run => run()",
		"const f = function run(){ run() }",
		"function f(){try { fail() } catch(run){ run() }}",
		"function f() { run(); const run = other }",
		"function f() { const run = () => {}; run() }",
		"function f() { function run(){}; run() }",
		"function f() { { const {value:run} = x; run() } }",
	} {
		src := "import {run} from './api';\n" + body + "\nexport function start(){ run() }"
		result, err := r.ParseFile("typescript", "script.ts", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Imported) != 1 || result.Edges[result.Imported[0].Edge].Line != 3 {
			t.Errorf("%s: wrong bindings %v", body, result.Imported)
		}
	}
}

func TestWebModuleIsolatesDamagedDeclarations(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const src = `import {send} from './other';
export function broken() { const value = ; send() }
export function clean() { send() }`
	result, err := r.ParseFile("typescript", "script.ts", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Exports) != 1 || result.Exports[0].Name != "clean" || len(result.Imported) != 1 || result.Edges[result.Imported[0].Edge].Line != 3 {
		t.Fatalf("unrelated syntax error changed call evidence: %v, %v", result.Exports, result.Imported)
	}
}

func TestWebModuleReexportScreen(t *testing.T) {
	for _, src := range []string{
		"export { run } from './other'",
		"export function get(){};export{send}from'./port'",
		"import x from './main'; export\ndefault x",
		"export /* docs */ {close} from './wire'",
		"import {foo} from './foo';export\u00a0{foo}",
	} {
		if !MayReexport([]byte(src)) {
			t.Errorf("missed %s", src)
		}
	}
	for _, src := range []string{"import x from './main'; export class C{}", "export const x = 1", "export {x}", "from; export "} {
		if MayReexport([]byte(src)) {
			t.Errorf("unnecessary refresh for %s", src)
		}
	}
}

func TestWebModuleExplicitReexports(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, path := range []string{"api.js", "api.ts", "api.tsx"} {
		lang, _ := LangForExt(path)
		src := `
import {encode as local} from './impl.js'
export {local as send}
export {read, close as stop, default as start} from './port'
export {factory as default} from '../shared'
export * from './unknown'
export * as tools from './helpers'
export {unused} from 'external'
export {remote as bad} from './a'
export {remote as bad} from './b'
export {missing as invalid} from './data?raw'
`
		if lang != "javascript" {
			src += "export type {Ignored} from './a'; export {type Hidden} from './b'"
		}
		res, err := r.ParseFile(lang, path, []byte(src))
		want := []Reexport{
			{"default", "../shared", "factory"},
			{"read", "./port", "read"},
			{"send", "./impl.js", "encode"},
			{"start", "./port", "default"},
			{"stop", "./port", "close"},
			{"tools", "./helpers", "*"},
		}
		if err != nil || !slices.Equal(res.Reexports, want) || len(res.Exports) > 0 {
			t.Errorf("%s: reexports=%v, exports=%v, err=%v", path, res.Reexports, res.Exports, err)
		}
	}
	for _, src := range []string{
		"import {run} from './a'; export {run}; run = other",
		"import type {run} from './a'; export {run}",
		"import * as ns from './a'; export {ns}",
		"const run = require('./a'); export {run}",
		"export {run} from './a'; export function run(){}",
		"export {run} from './a'; export {run} from 'pkg'",
		"import {run} from './a'; import {run} from './b'; export {run}",
		"export {run} from './a#ref'",
	} {
		res, err := r.ParseFile("typescript", "api.ts", []byte(src))
		if err != nil || len(res.Reexports) > 0 || len(res.Exports) > 0 {
			t.Errorf("%s: reexports=%v, exports=%v, err=%v", src, res.Reexports, res.Exports, err)
		}
	}
}
