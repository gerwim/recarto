# Language-fixture integration suite

Every ID in the [grammar registry](../parse/grammar/grammar.go) has a source
project with expected results under `testdata/<id>/`. The suite checks
extraction and resolution in several ways.

1. **Marked source projects.** `TestGrammarFixtures` rejects missing projects
   and syntax errors in the host grammar. `TestLanguageFixtures` runs the CLI
   checks below. Compile or type-check fixtures in a scratch directory with
   the language's own tools when available.
2. **Upstream cross-check.** Where the grammar publishes a `tags.scm` query,
   keep a copy under `internal/parse/testdata/upstream/`. The coverage test in
   `internal/parse/coverage_test.go` checks that node types in its definition
   and reference patterns appear in our query or have a documented exclusion.
   The marked fixtures check what the patterns actually match.
3. **Grammar-version pinning.** The registry compiles each query on first
   use. Parser tests exercise every grammar, including the queries shared
   across related languages. Keep any vendored tags query at the revision
   used for parsing.
4. **LSP cross-check.** For C#, Python and Rust, `lspcheck_test.go` asks the
   language server for `textDocument/references` at each marked definition
   except namespaces. Every reported location within the fixture must be
   marked. The server must also confirm each semantic usage for the same
   name. The check runs when the manifest's `lsp_command` is on PATH.
   Document server gaps in `lsp_known_misses` with a reason for each.
   A stale entry fails the test. An optional `lsp_probe` names a
   unique definition used across projects. The Rust fixture uses
   `crate_version` because its only cross-crate call is inside `println!`.
   That lets rust-analyzer load macro support before the checks run.

`go test ./internal/integration` indexes a small source project per
language with the actual CLI (`recarto index`). These checks use expectations
embedded in the fixture sources.

| subtest              | verifies                                                                  |
| -------------------- | ------------------------------------------------------------------------- |
| `fixture-hygiene`    | the fixture's own marker accounting (failures here = testdata bug)        |
| `census`             | indexed file/symbol totals — catches missing AND phantom definitions      |
| `outline`            | `graph outline` per file: exact (kind, line) multiset                     |
| `query`              | `graph query --path=` per file: exact (kind, qualified name, line) multiset |
| `grep`               | `graph grep -r '\bName\b'` equals an independent line scan EXACTLY (both directions), plus enclosing-symbol attribution on declaration lines |
| `search`             | `graph search --symbol=` surfaces every definition of that name           |
| `snippet`            | `graph snippet <qn>` returns the declaration (overload sets and partial/multi-file ambiguity included) |
| `impls`              | `graph impls` both directions per declared subtype relation               |
| `links`              | reference edges resolve to the marked symbol at the specified line        |
| `calls`              | `graph callers`/`callees` contain each marked call hop                    |
| `annotated`          | `graph annotated <Attr>` lists each decorated symbol                      |
| `reindex-idempotent` | re-running `recarto index` changes nothing                                |

The suite is deterministic: a fixed fixture, a fake clock, a temp store
(`RECARTO_CACHE_DIR`), and a non-git temp worktree (exercising the documented
filesystem-walk fallback); all comparisons are set/multiset-based.

## Testing parser changes

Run the fixture suite, the comparison between full and incremental indexing,
and the parser fuzzer from the repository root.

```sh
go test ./internal/parse/... ./internal/integration
go test ./internal/graph -run TestFixtureResolutionParity
go test -run '^$' -fuzz '^FuzzParseFile$' -fuzztime=5m -parallel=4 ./internal/integration
```

The normal test run also parses each source file truncated halfway through.
The fuzzer checks that definitions, references and bindings point into the
original file. When it saves an input, reproduce it with the printed
command and add a focused regression for the underlying failure.

## Expectation markers

Expectations live INLINE in the fixture sources (the technique Roslyn's own
find-references tests use), so line numbers can never drift from the code.
Markers start with the language's comment opener followed by `#` (for
example `//#` in C# and `##` in Python). Separate directives with semicolons.
For block comments, set `comment_end` in the manifest and close each marker
on the same line.

```
def <kind> <qualified.name>   a symbol the graph must index, declared on this line
ref <Name>                    this line is a usage of <Name> (LSP find-references semantics)
tok <Name>                    textual-only occurrence: grep finds it, an LSP may not count it
implicit <Name>               semantic-only reference: the LSP reports it but no token is on
                              the line (e.g. an implicit base-constructor call), so no textual
                              search can — a documented blind spot of the grep contract
impl <Sub> of <Super>         subtype/implementation relation declared here
link <Source> -> <Target>    resolved reference on this line, e.g. a view using a table
call <Caller> -> <Callee>     call edge; both sides accept Leaf or Type.Method
annot <Attr> on <Target>      <Target> is decorated with attribute <Attr> here
```

Authoring rules (the `fixture-hygiene` subtest enforces them mechanically):

- Mark EVERY definition the indexer is expected to produce — `census`,
  `outline` and `query` assert exact equality, so an unmarked symbol fails as a
  phantom and a marked-but-missing one fails as a miss.
- In the marker-stripped source text, every whole-word occurrence of a tracked
  simple name must be its `def` line or carry a `ref` marker. Concretely: never
  mention a tracked identifier in a string literal or an ordinary comment.
  This makes textual matches coincide with semantic usages, which is what lets
  `grep` be asserted exactly in both directions.
- Marker text itself may freely name other symbols (e.g. `call Main -> Swap` on
  a line where `Main` doesn't appear): the grep oracle reads the same full
  bytes the engine does, and hygiene checks the stripped text.
- Dotted names (namespaces) are exempt from hygiene: `\bA\.B\b` also matches
  `A.B.C` — textual-search semantics, not a fixture defect.
- Keep the fixture COMPILABLE (`dotnet build` for C#, `cargo build` for Rust,
  `pyright` with no errors for Python, in a scratch copy of `src/`): ground truth for `ref`
  markers is what the language's LSP would report, and that is only
  well-defined for valid code.

## Adding a language

1. Create `testdata/<lang>/manifest.json`:

   ```json
   {
     "language": "<recarto language id>",
     "comment": "//",
     "source_exts": [".ext"],
     "exclude_dirs": ["build-artifact-dirs"]
   }
   ```

2. Put a small but construct-complete project under `testdata/<lang>/src/`,
   annotated with the markers above. Cover everything the language has:
   every declaration kind the indexer supports, plus the call/usage shapes
   that have historically been missed (generic call sites, qualified base
   types, attribute/decorator forms, partial/nested/overloaded symbols).

3. `go test ./internal/integration` — no Go changes needed. Fix hygiene
   failures first (testdata bugs); remaining failures are engine findings.
