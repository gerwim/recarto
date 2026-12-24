# Language coverage

Run `recarto graph languages` to see the language IDs and file patterns in
the installed binary. The command works outside a repository. Indexing uses
the bundled Tree-sitter grammars and needs no project build, language server
or installed compiler.

```sh
recarto graph languages
recarto index
recarto graph query --lang=rust --kind=trait
recarto graph search --lang=csharp --symbol=Repository
recarto graph grep --glob='**/*.toml' dependencies
```

The same IDs work in the MCP `language` field of `search_graph`,
`query_graph` and `search_content`. A language filter selects indexed files
of that exact language. For text matches in other files, omit the language
filter and use a glob with `graph grep` or `search_content`.

## What gets indexed

The table gives representative filenames and constructs. The CLI lists
all recognized suffixes. Extensions are case-insensitive except for the
traditional C++ suffixes `.C` and `.H`. Special filenames such as `Gemfile`
use exact spelling.

| ID | Examples | Coverage highlights |
| --- | --- | --- |
| `bash` | `.sh`, `.bash`, `.bashrc` | Functions, commands and literal `source` paths |
| `c` | `.c`, `.h` | Functions, prototypes, structs, unions, enums, typedefs, macros and includes |
| `cpp` | `.cpp`, `.cc`, `.hpp`, `.ixx` | C constructs, namespaces, classes, methods, base classes and qualified calls |
| `csharp` | `.cs`, `.csx` | Namespaces, records, interfaces, members, local functions, attributes, typed calls and constructors |
| `dart` | `.dart` | Classes, mixins, extensions, named constructors, methods, annotations and imports |
| `elixir` | `.ex`, `.exs` | Modules, protocols, implementations, function heads and calls |
| `erlang` | `.erl`, `.hrl`, `.escript` | Modules, functions and their clauses, records, type aliases, macros, includes and remote calls |
| `fsharp` | `.fs`, `.fsx` | Namespaces, modules, types, union cases, members, functions and applications |
| `go` | `.go` | Functions, receiver methods, interfaces, aliases, generic types, imports and calls |
| `graphql` | `.graphql`, `.graphqls`, `.gql` | Schema types, fields, named operations, interfaces, directives, fragments and spreads |
| `haskell` | `.hs` | Modules, data types, constructors, classes, instances, bindings and applications |
| `hcl` | `.hcl`, `.tf`, `.tfvars` | Labeled blocks, variables, locals, resources, data sources, module references and outputs |
| `java` | `.java` | Packages, classes, interfaces, records, constructors, annotations and implementations |
| `javascript` | `.js`, `.jsx`, `.mjs`, `.cjs` | Classes, functions, arrow assignments, imports, calls and JSX components |
| `julia` | `.jl` | Modules, structs, functions, macro definitions and invocations |
| `kotlin` | `.kt`, `.kts` | Packages, classes, interfaces, functions, inheritance and calls |
| `lua` | `.lua` | Functions, table methods, calls and literal module loads |
| `objc` | `.m`, some `.h` | Objective-C interfaces, implementations, protocols, properties and message selectors |
| `ocaml` | `.ml` | Modules, classes, type definitions, variants, fields, functions and pipelines |
| `php` | `.php`, `.phtml` | Namespaces, classes, interfaces, traits, enums, functions and methods |
| `powershell` | `.ps1`, `.psm1` | Functions, commands, classes, methods and properties |
| `proto` | `.proto` | Packages, messages, oneofs, fields, enums, services, RPC methods, imports and type references |
| `python` | `.py`, `.pyw` | Classes, functions, decorators, imports, aliases, annotated receivers and inherited methods |
| `r` | `.R`, `.r` | Assigned functions, calls and literal package or source imports |
| `ruby` | `.rb`, `.rake`, `Gemfile` | Modules, classes, methods, calls and literal loads |
| `rust` | `.rs` | Modules, traits, implementations, generic bounds, associated types, functions, constants, statics and macros |
| `scala` | `.scala` | Packages, classes, traits, objects, enums, functions and calls |
| `sql` | `.sql` | Schemas, tables, views, indexes, functions, triggers and relation references |
| `svelte` | `.svelte` | Script declarations, calls, imports and component tags |
| `swift` | `.swift` | Types, protocols, extensions, initializers, functions, properties and calls |
| `tsx` | `.tsx` | TypeScript constructs and JSX component tags |
| `typescript` | `.ts`, `.mts`, `.cts` | JavaScript constructs, types, namespaces, interfaces, generics and typed calls |
| `vue` | `.vue` | Script declarations, calls, imports and component tags |
| `zig` | `.zig` | Functions, structs, enums, unions, tests and imports |

## Reading a graph result

Recarto extracts declarations and references from syntax. It uses lexical
scope, receiver types and inheritance where available. If multiple targets
remain possible, a call can appear under more than one candidate. Name-only
matches have lower confidence. Unresolved calls to external libraries are
normal. Overload selection, generated code, reflection and dynamic dispatch
can require a compiler or runtime.

Related languages can call across file boundaries. JavaScript, TypeScript,
TSX, Vue and Svelte form one group. C, C++ and Objective-C form another,
as do Java, Kotlin and Scala. Other languages resolve within their own ID.
Language filters stay exact even when a call crosses one of these boundaries.

- A plain `.h` starts with C. Recarto retries ambiguous headers with the C++
  and Objective-C grammars and keeps C if neither parses cleanly. The file's
  filter ID follows the selected grammar. A `.m` file is treated as Objective-C.
- C# lookups account for partial types, scoped aliases, argument counts,
  private methods, local functions, attribute shorthand and target-typed
  `new()`. A unique strong match can supply the declared return type for
  up to four dependent calls, including awaited `Task<T>` and `ValueTask<T>`
  results. Alias expansion is file-local. Project-wide imports, generic
  substitution and overloads that differ only by parameter type can still
  require compiler context.
- For unqualified Go calls, `package` identifies a unique function in
  the same package and directory. A local binding, another declaration
  or a different package can prevent that link.
- For JavaScript, TypeScript and Python, `import` can identify a direct
  call through an explicit import, including an alias. Recarto checks
  local bindings and requires an unambiguous module and export. It can
  follow relative script imports and local Python modules. Re-exports,
  dynamic imports, dependencies and custom loaders can leave calls
  unresolved.
- Go type questions use an offline method-set check on indexed source
  with the host's default build constraints. The checkout must be available.
  The check excludes `_test.go`, generic roots, aliases as separate results,
  empty interfaces and type constraints. It reads local `go.mod` module
  names. Outside the index it can compare imported names by package path
  but cannot inspect dependency methods or follow module replacements.
  A method-set match does not establish a runtime call.
- Rust distinguishes methods such as `reader.read()` from paths such as
  `io::read()`. Trait bounds on parameters and in `where` clauses can
  supply methods. Macro invocations are references. Recarto recognizes
  calls inside common macro arguments without expanding macros, evaluating
  conditional compilation or running build scripts. A negative trait impl
  such as `impl !Send for Handle` appears as a reference to the trait and
  is excluded from implementation results. For a question about a
  struct or enum, task context can show a method from an inherent `impl`
  with a direct receiver in the same file and qualified scope. This
  lookup skips trait implementations, external paths and duplicate types.
  A file named `tests.rs` counts as test code.
- For C# and Rust, capitalization can rule out a weak match to an unrelated
  function. For example, `Arc::new()` needs stronger evidence than a free
  function named `new`. Explicit types and qualified matches take priority.
- Vue and Svelte script blocks are parsed in place as JavaScript, TypeScript
  or TSX, preserving original line numbers. Uppercase component tags count
  as uses. Template expressions, styles and preprocessors have limited coverage.
- Python stub files (`.pyi`) are excluded to avoid duplicate declarations.
  Shell scripts with a `.sh` suffix use the Bash grammar.
- GraphQL operations link to named fragments and types. Resolving a field
  selection to a schema definition would require the parent type of each
  selection. Terraform references target the resource or data source even
  when an expression indexes into it or accesses one of its attributes.
- SQL syntax varies by database. DDL and relation references depend on the
  dialect. Dynamically assembled SQL and references inside strings are outside
  the parser's scope.

## Indexing and upgrades

Schema 39 invalidates the derived code graph once, including worktrees with
unchanged source files. The next index discovers newly supported files and
rebuilds the graph. Memories, bugs and todos remain in the store.

From schema 49 through 58, Recarto queues incremental refreshes on
existing graphs. The next index builds compact semantic descriptions,
updates numbered words, checks C and C++ loop macros, changes Rust test
classification and refreshes module information for JavaScript, TypeScript,
Python and Go. A Go parser refresh covers `new(value)`. Schema 58 adds
receiver metadata for Rust files with `impl` blocks. The normal refresh
preserves the graph change history and memories. Run `recarto index` in
each checkout before an agent session to pay this cost up front.

The parser accepts incomplete source during edits. It limits repeated
reads and time spent in native error recovery. If it cannot recover within
those limits, indexing reports the affected file and leaves the worktree
due for another pass. A later successful index restores the graph.

The [fixture suite](../internal/integration/README.md) shows how to verify
each language and add regression cases.
