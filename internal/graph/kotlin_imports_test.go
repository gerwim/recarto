package graph

import (
	"slices"
	"testing"
)

func checkKotlinImports(t *testing.T, e *Engine, wt string, want ...string) {
	t.Helper()
	rows, err := e.st.DB.Query(`SELECT e.dst_name,coalesce(n.qualified_name,'-'),coalesce(n.kind,'-'),coalesce(tf.worktree,s.worktree)
 FROM files s JOIN edges e ON e.file_id=s.id
 LEFT JOIN nodes n ON n.id=e.dst_node_id LEFT JOIN files tf ON tf.id=n.file_id
 WHERE s.path='Use.kt' AND s.worktree=? AND e.kind='imports' ORDER BY e.start_byte`, wt)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var name, target, kind, tree string
		if err := rows.Scan(&name, &target, &kind, &tree); err != nil {
			t.Fatal(err)
		}
		if tree != wt {
			t.Fatalf("import crossed worktrees: %s", target)
		}
		got = append(got, name+" "+target+" "+kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got imports %q\nwant %q", got, want)
	}
}

func TestKotlinImportNames(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "Use.kt", `package client
import api.Reader as Source
import api . JavaReader
import api.fetch
import api.Experimental
import api.MAX_DEPTH
import api.Client.Companion.open
import api.Client.Companion.VERSION
import api.Client.Companion.save
import api.Client.open as instance
import api.Factory.Named.make
import api.Options.DEFAULT
import java.net.Proxy
import external.Reader
import absent.util.*
import api.hidden
`)
	writeBumped(t, wt, "Wrong.kt", "package unrelated\nclass Reader\nclass JavaReader\nclass Proxy\nclass util\nfun fetch() = 0\n")
	writeBumped(t, wt, "JavaReader.java", "package api; public class JavaReader {}")
	writeBumped(t, wt, "Library.kt", `package api
interface Reader
fun fetch() = 1
@Retention(AnnotationRetention.RUNTIME)
annotation class Experimental
const val MAX_DEPTH = 5
class Client {
  fun open() = false
  fun save() = Unit
  companion object {
    const val VERSION = 1
    fun open(value: Int) = value
  }
}
class Factory {
  companion object Named {
    fun make() = 1
  }
}
object Options {
  val DEFAULT = 7
}
fun other() {
  val hidden = 1
}
`)
	e := fromScratch(t, wt)
	checkKotlinImports(t, e, wt, "Reader api.Reader interface", "JavaReader api.JavaReader class", "fetch api.fetch function",
		"Experimental api.Experimental class", "MAX_DEPTH api.MAX_DEPTH property", "open api.Client.open method",
		"VERSION api.Client.VERSION property", "save - -", "open - -", "make api.Factory.Named.make method",
		"DEFAULT api.Options.DEFAULT property", "Proxy - -", "Reader - -", "util - -", "hidden - -")
	var companion int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM edges e JOIN nodes n ON e.dst_node_id=n.id
 WHERE e.kind='imports' AND e.dst_name='open' AND n.dispatch='companion'`).Scan(&companion); err != nil || companion != 1 {
		t.Fatalf("selected %d companion methods, err %v", companion, err)
	}
}

func TestKotlinImportEdits(t *testing.T) {
	wt, other := t.TempDir(), t.TempDir()
	const imports = "package client\nimport api.Reader as In\nimport api.Http.Companion.open\n"
	const library = "package api\nclass Reader\nclass Http {\n  companion object {\n    fun open() = 1\n  }\n}\n"
	writeBumped(t, wt, "Use.kt", imports)
	writeBumped(t, wt, "Wrong.kt", "package different\nclass Reader\nclass Http {\n fun open() = 0\n}\n")
	e := fromScratch(t, wt)
	writeBumped(t, other, "Use.kt", imports)
	writeBumped(t, other, "Api.kt", library)
	if err := e.Reconcile(t.Context(), other, FSSource{Root: other}); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct{ file, text, reader, method string }{
		{"Api.kt", library, "api.Reader class", "api.Http.open method"},
		{"Api.kt", "package api\nclass Reader\nclass Http {\n fun open() = 0\n}\n", "api.Reader class", "- -"},
		{"Api.kt", "package moved\nclass Reader\n", "- -", "- -"},
		{"Use.kt", "package client\nimport moved.Reader\nimport api.Http.Companion.open\n", "moved.Reader class", "- -"},
	} {
		writeBumped(t, wt, step.file, step.text)
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		checkKotlinImports(t, e, wt, "Reader "+step.reader, "open "+step.method)
		checkKotlinImports(t, e, other, "Reader api.Reader class", "open api.Http.open method")
		if got, want := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != want {
			t.Fatalf("edit %d incremental\n%s\nclean\n%s", i, got, want)
		}
	}
}

func TestKotlinPropertyIsNotAMethod(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "Widget.kt", "package ui\nobject Widget {\n  val size = 5\n  fun size() = size\n}\n")
	writeBumped(t, wt, "Use.kt", "package ui\nfun run() = Widget.size()\n")
	e := fromScratch(t, wt)
	check := func(want int) {
		t.Helper()
		var method, properties int
		if err := e.st.DB.QueryRow(`SELECT count(*) FILTER(WHERE n.kind='method'),count(*) FILTER(WHERE n.kind='property')
 FROM edges e JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes n ON n.id=ec.dst_node_id
 WHERE e.kind='calls' AND e.dst_name='size'`).Scan(&method, &properties); err != nil {
			t.Fatal(err)
		}
		if properties != 0 || method != want {
			t.Fatalf("want %d methods, got %d properties, %d methods", want, properties, method)
		}
	}
	check(1)
	writeBumped(t, wt, "Widget.kt", "package ui\nobject Widget {\n val size = 5\n}\n")
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestKotlinPropertyBindings(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "Types.kt", `package api
class Format {
  fun save() = 0
}
class Other {
  fun save() = 1
}
`)
	writeBumped(t, wt, "Use.kt", `package api
val format = Format()
fun run() = format.save()
object Console {
  val log: Format = Format()
  fun write() = log.save()
}
class Client {
  fun send() = buffer.save()
  companion object {
    val buffer = Format()
  }
}
class Service {
  companion object Named {
    val writer = Format()
    fun send() = writer.save()
  }
}
`)
	e := fromScratch(t, wt)
	for _, recv := range []string{"format", "log", "buffer", "writer"} {
		if got := candidateTargets(t, e, "save", recv); got["api.Format.save"] != "typed" || len(got) != 1 {
			t.Errorf("%s.save should use its declared or inferred type, got %v", recv, got)
		}
	}
}

func TestKotlinAnonymousPropertyCalls(t *testing.T) {
	wt := t.TempDir()
	const library = `package api
interface Loader {
  fun load(): Int
}
object Owner {
  val handler = object : Loader {
    override fun load() = 1
  }
  val current = object : Loader {
    override fun load() = 2
  }
}
`
	writeBumped(t, wt, "Owner.kt", library)
	writeBumped(t, wt, "Use.kt", `package api
interface Reader {
  fun load(): Int
}
class handler {
  fun load() = 0
}
fun read(handler: Reader) = handler.load()
fun readOther(other: handler) = other.load()
fun choose(reader: Reader) = reader
fun readLocal(reader: Reader): Int {
  val current = choose(reader)
  return current.load()
}
fun run() = Owner.handler.load()
`)
	e := fromScratch(t, wt)
	check := func() {
		t.Helper()
		for _, tc := range []struct{ recv, target, method string }{
			{"handler", "api.Reader.load", "typed"},
			{"other", "api.handler.load", "typed"},
			{"Owner.handler", "api.Owner.handler.load", "static"},
		} {
			if got := candidateTargets(t, e, "load", tc.recv); len(got) != 1 || got[tc.target] != tc.method {
				t.Errorf("%s.load should use %s (%s), got %v", tc.recv, tc.target, tc.method, got)
			}
		}
		// No known receiver type. A variable name alone must not
		// promote an unrelated property to a static match.
		if got := candidateTargets(t, e, "load", "current"); got["api.Owner.current.load"] == "static" {
			t.Errorf("unqualified variable matched an anonymous object: %v", got)
		}
	}
	check()
	for _, text := range []string{"package api\nobject Owner\n", library} {
		writeBumped(t, wt, "Owner.kt", text)
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		if got, want := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != want {
			t.Fatalf("incremental\n%s\nclean\n%s", got, want)
		}
	}
	check()
}

func TestKotlinQualifiedReceiver(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "Library.kt", `package api.reader
class Client {
  class Factory<T> {
    fun create() = 0
  }
}
class Other {
  class Factory {
    fun create() = 1
  }
}
fun Client.fetch() = 1
`)
	writeBumped(t, wt, "Use.kt", `package app
import api.reader.Client
import api.reader.Other
import api.reader.fetch
fun run(reader: Client, factory: Client.Factory<Other.Factory>?) {
  reader.fetch()
  factory?.create()
}
`)
	e := fromScratch(t, wt)
	if got := candidateTargets(t, e, "create", "factory"); len(got) != 1 || got["api.reader.Client.Factory.create"] != "typed" {
		t.Errorf("expected a single nested factory, got %v", got)
	}
	if got := candidateTargets(t, e, "fetch", "reader"); len(got) != 1 || got["api.reader.fetch"] == "" {
		t.Errorf("expected the imported extension, got %v", got)
	}
}
