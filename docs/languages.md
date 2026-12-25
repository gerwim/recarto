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
  and Objective-C grammars. If neither parses cleanly, a C++ parse with
  fewer syntax errors can win when it contains a complete template
  declaration outside a `__cplusplus` guard. The file's filter ID follows
  the selected grammar. A `.m` file is treated as Objective-C.
- When a standalone uppercase macro hides a template or a named namespace,
  Recarto can retry the damaged C++ parse with the marker blanked out. It
  checks the position of each recovered declaration and requires the total
  extent of syntax errors to shrink. Namespace recovery runs only after
  the file has been identified as C++. Conditional blocks inside a class
  keep the class as the method owner. Recarto does not expand macros or
  evaluate which preprocessor branches the compiler selects.
- C++ class, struct and union specializations with bodies own their
  methods. `Filter<T*>` and `Filter<int>` both use the base name `Filter`.
  Check their signatures to tell the specializations apart.
- For C++ calls with a known argument count, Recarto can rule out a
  function with too few parameter slots. It leaves the minimum open
  because another declaration may supply defaults. Variadic parameters,
  pack expansions and damaged lists can leave the count unknown.
- Java calls check argument counts, including varargs, record constructors
  and explicit receiver parameters. Lookup follows explicit type imports,
  a single generic upper bound and up to eight levels of inherited methods.
  An unresolved typed receiver no longer guesses a method on an unrelated
  class. For tied overloads of the same member in one file, Recarto can
  compare the types of literals, casts, constructions, local variables
  and method parameters. An array subscript removes one dimension and
  an array's `length` has type `int`. A reference array can select
  `Object[]` over one-dimensional primitive arrays. Recarto uses only
  positions where declarations differ and keeps alternate candidates.
  An incomplete list leaves the argument count open. Generic substitutions,
  widening, boxing, wildcard imports, anonymous classes and missing
  dependencies can still make targets ambiguous.md).
- C# lookups account for partial types, scoped aliases, argument counts,
  private methods, local functions, attribute shorthand and target-typed
  `new()`. A unique strong match can supply the declared return type for
  up to four dependent calls, including awaited `Task<T>` and `ValueTask<T>`
  results. For closely matched methods in one file, built-in types from
  literal values, casts, parameters and explicitly typed locals can break
  a tie. Every differing position must agree. Simple named types can
  help with calls to sibling methods in the same file. Explicit interface
  implementations are candidates through their contract. Direct class
  calls skip them. Named arguments, optional
  parameters, generics and user-defined conversions can still require
  compiler context. Alias expansion is file-local.md).
- For unqualified Go calls, `package` identifies a unique function in
  the same package and directory. A local binding, another declaration
  or a different package can prevent that link. For typed calls, Recarto
  checks the receiver's package, lexical scope, type assertions and
  single-type switch cases. It can follow a local factory result,
  including a position in a multiple assignment, or a method promoted
  by one embedded local type. An interface call identifies its declared
  contract. Imported type names give weaker evidence because aliases
  and module roots can differ.
- For JavaScript, TypeScript and Python, `import` can identify a direct
  call through an explicit import, including an alias. Recarto checks
  local bindings and requires an unambiguous module and export. It can
  follow local Python modules and relative script imports. For JavaScript,
  TypeScript and TSX this includes up to four explicit ES re-exports,
  such as `export {send as publish} from "./wire"`. Each step must have
  a unique path in the current worktree. Wildcard exports, type-only
  imports, dynamic imports, dependencies and custom loaders can leave
  calls unresolved.
- Python constructors can identify a class under an imported alias.
  A direct annotation or constructor assignment can also narrow a method
  call to the class in that module. Recarto requires a unique class and
  consistent use of the local name. A hidden or conflicting import can
  prevent this. Constructors remain low-confidence leads.
- For multiple Python bases, Recarto uses C3 method resolution order when
  the indexed class headers and links establish the hierarchy. A call to
  `super()` starts after the enclosing class. Unresolved bases, dynamic
  headers, inconsistent parent lists and hierarchies beyond eight levels
  or 64 classes retain the nearest candidate lookup. Runtime subclasses
  can change the order.
- Kotlin imports match the entire package and member path, including
  imports from Java. The graph keeps a default companion method's short
  display name, such as `Client.open`, and distinguishes it from an
  instance method for `import api.Client.Companion.open`. It also indexes
  package and object properties. Their receiver types remain visible
  outside initializers. A static match on a method of an anonymous object
  requires the owner, as in `Owner.handler.load()`. The import check
  covers the declaration.
  It does not expand star imports, rewrite aliased calls or choose a
  platform source set.
- Ruby superclass names and construction calls keep their constant path.
  For `Jobs::Worker.new`, a class named `Worker` in an unrelated module
  is insufficient. A leading `::` requires the entire path from the root.
  Relative paths can match the end of a nested class name. This does
  not run autoloaders or infer constants assigned at runtime.
- PHP imports, base classes, interfaces, trait uses and attributes use the
  namespace and applicable aliases, including grouped imports. An
  explicit name must identify a unique declaration in the worktree.
  Functions and types can share a name. A named type on a property or
  parameter also limits which methods a call can reach, including
  inherited methods. Dynamic forwarding, constant imports, runtime
  aliases and Composer autoloading are outside this lookup.
- A qualified JavaScript or TypeScript base such as `UI.View` keeps its
  prefix. Recarto checks local qualified names and relative module imports,
  including an explicit namespace export such as `export * as UI from "./ui"`.
  Class inheritance needs a runtime value. An interface or an `implements`
  clause can also use a type-only import. Dynamic and external qualifiers
  may still be visible as references without a verified destination.
- When selecting source excerpts, Recarto can parse a JavaScript,
  TypeScript or TSX method in a temporary class body. This keeps the
  original statement offsets and avoids parsing a large enclosing file
  for a method that cannot stand alone. The extra syntax never appears
  in snippets, files or the index.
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
  For `self.read()` and `Self::new()`, a unique compatible method in
  the caller's own inherent block can exclude unrelated implementations.
  A method on a borrowed receiver can still have a trait alternative.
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

From schema 49 through 76, Recarto queues incremental refreshes on
existing graphs. The next index builds compact semantic descriptions,
updates numbered words, checks C and C++ loop macros, changes Rust test
classification and refreshes module information for JavaScript, TypeScript,
Python and Go. A Go parser refresh covers `new(value)`. Schema 58 adds
receiver metadata for Rust files with `impl` blocks. Schema 59 checks
previously indexed C headers with a `.h` extension for C++ templates.
It replaces the graph only if the selected language changes. Schema 60
checks JavaScript, TypeScript and TSX files for re-exports and revisits
their callers without rebuilding unchanged definitions. Schema 61
updates Go package keys, receiver scopes and return types. Schema 62
checks qualified base types in scripts, including those in Vue and Svelte
files. For unchanged files it updates existing references and refreshes
affected method calls. Schema 63 revisits competing targets for Rust
calls on `self` or `Self`. Schema 64 checks Python classes with multiple
bases and the calls affected by method order. Schema 65 adds Python
class exports and imported receiver types. Schema 66 reparses Java files
to resolve calls with argument counts and imports. Schema 67 adds type
information for Java arguments. Upgrading through both versions takes
one parsing pass. Schema 68 checks C++ files and `.h` files indexed as C
for specializations and templates hidden by a macro. Files without
`template` skip this parser refresh. Schema 69 reparses C# files for
overload resolution. Schema 70 reparses PHP files to qualify references
within their namespaces. Schema 71 reparses Kotlin for qualified imports,
companion members, importable properties and marker annotations.
Schema 72 keeps Kotlin property bindings in scope and checks for
calls on unrelated variables with the same spelling as a property.
An upgrade across both versions reparses each Kotlin file once.
Schema 73 reparses Ruby files for qualified class names.
Schema 74 refreshes Java calls with array arguments. Upgrading across
schemas 66, 67 and 74 takes one reparse per Java file.
Schema 75 records file identity and status change time on Linux and
macOS. The first full file listing after upgrading checks older hashes
and keeps existing declarations when the contents match.
Schema 76 refreshes all files indexed as C++ for namespace and method
ownership, parameter counts and argument counts.
Schema 77 rechecks Git checkouts on the next index, including clean
ones. This detects edits recorded by a hook and then undone outside
the editor. It does not force a full reparse.
The normal refresh preserves the graph change history
and memories. Run `recarto index` in each checkout before an
agent session to pay this cost up front.

The parser accepts incomplete source during edits. It limits repeated
reads and time spent in native error recovery. When several processes
compete for CPU, an index on Linux, macOS or Windows can resume a timed
out parse up to four times within a total 30-second limit. Each resume
uses the remaining CPU budget and retains the read limits. Interactive
fragment lookups keep their shorter deadline. If the parser cannot
recover, indexing reports the affected file and leaves the worktree
due for another pass. A later successful index restores the graph.

The [fixture suite](../internal/integration/README.md) shows how to verify
each language and add regression cases.
