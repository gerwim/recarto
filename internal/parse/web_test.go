package parse

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/parse/grammar"
)

func TestFlowJavaScriptKeepsTheOriginalSpans(t *testing.T) {
	reg, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	const source = `/**
 * @flow strict
 */
type Apply<T> = T => void;
export type Link<T> = { next: (T => mixed) | null };
export function publish<T>(item: T, send: T => void): void {
  send(item);
}
function display<T>(x: T) {
  return <section>{x}</section>;
}
`
	src := []byte(strings.ReplaceAll(source, "\n", "\r\n"))
	before := bytes.Clone(src)
	res, err := reg.ParseFile("javascript", "publish.js", src)
	if err != nil || res.Language != "javascript" || !slices.Equal(names(res.Symbols, "function"), []string{"publish", "display"}) {
		t.Fatalf("flow definitions: %s %v %v", res.Language, res.Symbols, err)
	}
	for _, s := range res.Symbols {
		if s.Name != "publish" {
			continue
		}
		decl := src[s.StartByte:s.EndByte]
		if s.NameLine != 6 || s.EndLine != 8 || !bytes.HasPrefix(decl, []byte("export function publish<T>")) || !bytes.Contains(decl, []byte("send: T => void")) {
			t.Fatalf("wrong declaration: %q %+v", decl, s)
		}
		tree := grammar.ParseSourceRange("javascript", src, decl)
		if tree == nil {
			t.Fatal("missing tree for typed fragment")
		}
		defer tree.Close()
		if body := CallableBodyAt(tree.RootNode(), 0, uint(len(decl))); body == nil || !strings.Contains(body.Utf8Text(decl), "send(item)") {
			t.Fatal("lost the body in a fragment without a pragma")
		}
	}
	if !bytes.Equal(src, before) {
		t.Fatal("parser modified source")
	}
}

func TestWebFactoryBindingsAreNotInferredCalls(t *testing.T) {
	reg, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	const code = `export const send = trace("events")(function* (id) {
  yield deliver(id)
})
const capture = prepare(function* () { yield collect() })
const backed = instrument("db")(async (db) => { return db.read() })
const rows = items.map(i => { return i.name })
const other = wrap(function (x) { return x })
const nested = wrap({run: () => call()})
const zipped = zip(function* () {}, function* () {})
const value = make()(v => v + 1)
const direct = () => ok()
`
	for _, lang := range []string{"typescript", "tsx", "javascript"} {
		parsed, err := reg.ParseFile(lang, "send.js", []byte(code))
		if err != nil {
			t.Fatal(err)
		}
		if got := names(parsed.Symbols, "binding"); !slices.Equal(got, []string{"send", "capture", "backed"}) {
			t.Errorf("%s bindings: %v", lang, got)
		}
		if got := names(parsed.Symbols, "function"); !slices.Equal(got, []string{"direct"}) {
			t.Errorf("%s functions: %v", lang, got)
		}
		for _, s := range parsed.Symbols {
			if s.Name == "send" && (s.StartLine != 1 || s.EndLine != 3 || !strings.HasPrefix(code[s.StartByte:s.EndByte], "export const send")) {
				t.Errorf("wrong scope for %s: %+v", lang, s)
			}
		}
	}
}
