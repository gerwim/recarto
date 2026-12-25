# Recarto

**Cross-session memory and a code graph for AI coding agents — one static binary.**

**AI-generated.** Recarto's code is written by AI coding agents, orchestrated with [Kanship](https://kanship.com).

Recarto helps coding agents spend fewer tokens finding the right code and
remembering earlier work. It indexes definitions and references with tree-sitter
and stores decisions, fixes and preferences across sessions. An agent can ask
for a single function, likely tests and relevant history in one MCP call.
Lifecycle hooks supply short hints when the current request names indexed code.

Use Recarto on its own or alongside an orchestrator such as Kanship. The
orchestrator can keep its own task handoff. Recarto supplies reusable knowledge
and code evidence for the current checkout.

Everything lives in a shared per-repo SQLite cache **outside** your working tree
(`~/.cache/recarto/<repo-id>/`), keyed by the repository and tagged per branch and
worktree. Nothing is committed, so there are no file-merge conflicts.

Supported agents: **Claude Code**, **OpenCode** (1.x and 2.x), **GitHub Copilot
CLI**, and **Antigravity CLI** (`agy`). Each host exposes different tools and hooks, so what Recarto can see differs
per host; see [Shell searches and file views](#shell-searches-and-file-views).

---

## What it does

- **Memory** — `record_memory` / `recall_memory`: token-budgeted, branch-aware recall
  ranked by hybrid BM25, semantic embeddings and structural refs behind a relevance
  floor; near-duplicates are reinforced, not duplicated.
- **Bugs** — `record_bug` / `search_bugs`: searchable bug history (error, root cause,
  fix), surfaced just-in-time when you read or edit the related file.
- **Task context** — `get_task_context` looks up code, [settings](#looking-up-settings),
  quoted messages and related history. Use `evidence="auto_v1"` to let Recarto
  choose locations or [source passages](#trying-source-passages) for the question.
- **Impact** — `analyze_impact` follows incoming references up to four hops,
  separates test code from other uses and reports confidence for each path.
- **Code graph** — `search_graph` / `get_code_snippet` / `trace_call_path` /
  `find_implementations` / `find_annotated` / `search_content` / `get_architecture` /
  `query_graph`: query symbols, call paths, interface implementations, attribute/
  decorator usages and module structure instead of reading whole files. Re-indexed
  incrementally as the agent edits.
  Ask a [plain-language question](#finding-code-by-intent) when you don't know
  the symbol. If you have likely names, pass them in `candidate_symbols`.
- **Session injection** — at session start Recarto injects the most relevant memories
  for the current branch, a compact module map, and recent bugs.
- **HTTP memory sync** (optional) — converge memories across machines working the same
  repo, while staying fully functional offline. See
  [Sharing memory across machines](#sharing-memory-across-machines-http-sync).

Memory recall and code search use the local Model2Vec
[`potion-base-8M`](https://huggingface.co/minishlab/potion-base-8M)
model (about 8 MB, MIT). For task descriptions of three or more words,
memory recall also uses
[`all-MiniLM-L6-v2`](https://huggingface.co/sentence-transformers/all-MiniLM-L6-v2)
(about 22 MiB, Apache-2.0) to rerank up to 24 candidates per store.
Both models ship in the binary. Searches need no service, API key or download.

Recarto computes and saves contextual MiniLM vectors in SQLite when a note
is recorded (or on the first question about an imported note). Short notes
use one 128-token WordPiece window over the title and start of the body;
longer notes store up to six overlapping title-prefixed windows so details
later in the body are covered without extra query-time transformer passes.
BM25 and reference matching still cover the whole note. Session start and
lexical hooks skip the extra pass.

- Set `RECARTO_SEMANTIC=fast` to use only the lightweight model.
- Set `RECARTO_SEMANTIC=0` to disable local embeddings.
- Set `RECARTO_RECALL_FLOOR=0` to disable the memory relevance floor.

Long-running MCP servers cache up to 16,384 full first-pass vectors per
store. For larger stores the default model can keep compact bounds for up
to 57,344 notes. Recarto skips a full vector only when it cannot change the
shortlist. It scores contenders, text matches and any remaining notes using
the original vectors. The revision check and reads share a SQLite snapshot
so edits from other processes invalidate the cache. Restarting a server
reuses embeddings saved in SQLite. Query vectors live for one request.
Code search separately caches up to 2,048 encoded symbol descriptions.

## Install

Recarto is a single self-contained binary (no runtime dependencies).

### Download a prebuilt binary

Prebuilt binaries are published on <https://releases.gerwim.com/recarto/>:

| Platform | File |
|---|---|
| **Linux x64** | `recarto-linux-amd64` (static musl) |
| **Windows x64** | `recarto-windows-amd64.exe` |

On any other platform, [build from source](#build-from-source).

[`index.json`](https://releases.gerwim.com/recarto/index.json) lists every version
(`latest` is the newest) with each file's sha256.

**Linux**

```sh
curl -fLo recarto https://releases.gerwim.com/recarto/<version>/recarto-linux-amd64
echo "<sha256 from index.json>  recarto" | sha256sum -c -
chmod +x recarto
sudo mv recarto /usr/local/bin/recarto      # or anywhere on your PATH
recarto version
```

**Windows (PowerShell)**

```powershell
Invoke-WebRequest https://releases.gerwim.com/recarto/<version>/recarto-windows-amd64.exe -OutFile recarto.exe
(Get-FileHash .\recarto.exe -Algorithm SHA256).Hash   # must equal the sha256 in index.json
# Move recarto.exe to a folder on your PATH, e.g. %USERPROFILE%\bin
mkdir $HOME\bin -Force
Move-Item .\recarto.exe $HOME\bin\
setx PATH "$($env:PATH);$HOME\bin"          # new terminals pick this up
recarto version
```

### Build from source

Requires **Go 1.26.4 or later** and a C compiler. Recarto links tree-sitter via
CGO, so a C toolchain is needed.

```sh
git clone https://github.com/gerwim/recarto.git
cd recarto

# Host build (uses your system C compiler — best on macOS for the darwin binary):
make native            # → releases/recarto

# Cross-compile the release targets (requires `zig`):
make linux             # → releases/linux-amd64/recarto   (static musl)
make windows           # → releases/windows-amd64/recarto.exe
make darwin            # → releases/darwin-arm64/recarto   (see note below)
make all               # linux + windows + darwin
```

Or install straight to your `GOPATH/bin`; this also needs a C compiler:

```sh
go install github.com/gerwim/recarto/cmd/recarto@latest
```

Release tags have no `v` prefix, so Go resolves `@latest` to the newest commit on
`master`, and that binary reports a development version (`0.1.0-dev`). Run
`recarto update` to replace it with the latest signed release.

`zig` is used only as a cross-compiler (`zig cc`) and is never shipped. Install it
from <https://ziglang.org/download/> (or `brew install zig`).

**linux** and **windows** cross-build from any host with zig. The **darwin** target
additionally needs the macOS SDK frameworks (`CoreFoundation`, `Security`, linked by
Go's `crypto/x509`), which zig does not bundle — so build it on a macOS host
(`make native`) or with an SDK available (e.g. [osxcross](https://github.com/tpoechtrager/osxcross)).

## Updating

`recarto update` upgrades (or downgrades) the binary in place from
`https://releases.gerwim.com/recarto/`. Releases are signed with
[minisign](https://jedisct1.github.io/minisign/); the public key is embedded in the
binary, so a download is applied only if **both** its signature and its sha256 verify
— a compromised mirror cannot ship a malicious update.

```sh
recarto update                 # pick the latest (default) or, interactively, an older version
recarto update --version 1.3.0 # install a specific version (downgrade / pin)
recarto update --list          # list available versions
recarto update --check         # report whether an update exists; exit 0 = current, 10 = available
recarto update --yes           # skip prompts (always installs the latest)
```

`update` makes no changes under `--check`/`--list`. If the binary lives on a
read-only path (e.g. `/usr/local/bin`), re-run with the privileges needed to replace
it. Development builds (non-release versions) are always offered the latest release.

When upgrading from schema 33 to 45, Recarto rebuilds the derived code graph
on the next index and refreshes cached memory embeddings on demand. Stored
memories and graph change history survive the upgrade. For a large checkout,
run `recarto index` once before starting the agent to cover the rebuild.
Use the same Recarto version for all clients sharing the store.

Upgrading from schema 47 to 49 refreshes the JavaScript, TypeScript, TSX,
Vue, Svelte and GraphQL parsers. The next index reads unchanged files once
to build a sparse text index. It stores fingerprints for candidate lookup.
Returned code still has to match the current file. Run `recarto index`
before a session to keep this first pass off the agent's critical path.

Upgrading from schema 49 to 58 adds compact search records for
declarations, updates identifier splitting and refreshes language metadata
for the [affected files](docs/languages.md#indexing-and-upgrades). Run
`recarto index` once in each active checkout. A checkout indexed with
`RECARTO_SEMANTIC=fast` or `0` can finish building semantic records
from the stored graph when the default mode is enabled again.

Schemas 59 through 74 check C headers for C++ templates, refresh Go method
calls, follow explicit JavaScript and TypeScript re-exports and qualified
base types, and revisit ambiguous Rust calls on `self` and `Self`.
They also check Python method order across multiple base classes and
follow directly imported classes through aliases and instance calls.
Java files are reparsed for imports, inheritance and overloads, including
argument types that are visible in source. Schema 68 checks
C++ files and C headers for specializations and templates hidden by
a standalone macro. Schema 69 reparses C# files so explicit argument
types can distinguish overloaded methods, including calls across files.
Schema 70 refreshes PHP imports, base classes and typed receivers
using their namespaces and aliases. Schema 71 reparses Kotlin files for
qualified imports, companion members and importable properties.
Schema 72 restores receiver types outside Kotlin property initializers.
Upgrading across both Kotlin changes takes one reparse per Kotlin file.
Schema 73 preserves Ruby namespaces when resolving base classes and
calls to `new`. Schema 74 reparses Java files to distinguish overloads
called with arrays, array elements or array lengths.

Schema 75 records the inode and status change time on Linux and macOS.
On the first file listing after upgrading from an earlier version, Recarto
reads the files to check stored hashes. Unchanged declarations keep
their IDs. Allow extra time for large checkouts.

Schema 76 reparses C++ files for namespaces hidden by macros, methods
inside conditional blocks and calls with too many arguments for an
overload.

Schema 77 rechecks each Git checkout once, even when it looks clean.
This repairs indexes that still contain an edit undone with `git restore`.
Unchanged checkouts can skip the file walk again after that check.

Stop existing MCP servers before switching versions, run
`recarto index` in each checkout and restart the clients.

### Releasing

Tag a commit (`git tag X.Y.Z && git push origin X.Y.Z`). GitLab CI cross-compiles the
Linux and Windows binaries, computes sha256s, merges `index.json`, signs it with
minisign, and uploads the binaries + manifest + signature to the Cloudflare R2 bucket
behind `releases.gerwim.com`. The minisign secret key and R2 credentials live only in
masked CI variables; the minisign **public** key is committed
(`internal/update/pubkey.go`) and embedded in the binary.

The one-time setup — extracting the macOS SDK, building/pushing the builder image,
the Cloudflare R2 bucket, and the exact GitLab CI/CD variables — is documented in
[`ci/README.md`](ci/README.md).

## Setup

From inside a git repository, run:

```sh
recarto init
```

`recarto init` **auto-detects** which agents are installed (`claude`, `opencode`,
`copilot`, `agy` on your `PATH`) and configures each one. When run interactively it asks
whether to install at **repo** scope (this project) or **user** scope (global).

Flags:

```
recarto init [--agent claude,opencode,copilot,agy] [--scope user|repo] [--core | --task-only]
```

What each agent gets:

| Agent | MCP server | Hooks | Instructions |
|---|---|---|---|
| **Claude Code** | `.mcp.json` (repo) / `~/.claude.json` (user) | `.claude/settings.json` / `~/.claude/settings.json` | `AGENTS.md` / `~/.claude/CLAUDE.md` |
| **OpenCode** | `opencode.json` / `~/.config/opencode/opencode.json` | `.opencode/plugins/recarto.js` / `~/.config/opencode/plugins/recarto.js` (generated) | `AGENTS.md` / `~/.config/opencode/AGENTS.md` |
| **Copilot CLI** | `.mcp.json` / `~/.copilot/mcp-config.json` | `.github/hooks/recarto.json` / `~/.copilot/hooks/recarto.json` | `AGENTS.md` / `~/.copilot/copilot-instructions.md` |
| **Antigravity CLI (`agy`)** | `.agents/mcp_config.json` / `~/.gemini/config/mcp_config.json` | `.agents/hooks.json` / `~/.gemini/config/hooks.json` | `AGENTS.md` / `~/.gemini/AGENTS.md` |

The instructions are a short block of rules between `<!-- recarto:begin -->` and `<!-- recarto:end -->`: what to record and recall, and which Recarto tool to use instead of reading whole files or grepping. How to use each tool is in the tool's own description. The block names them as tools of the `recarto` MCP server and tells the agent to load them by that name when its host loads tools on demand. Re-running `recarto init` replaces the block, also one written by an older version, and leaves the rest of the file as it is.

`recarto init` is idempotent — re-running merges only what's missing and preserves
your existing config.

On Windows, Claude Code starts Recarto's hooks directly, without a shell: `command` is
the path to `recarto.exe` and the hook's arguments are in `args`. This needs Claude Code
2.1.139 or later; `recarto init` and `recarto doctor` say so when they find an older
one. Re-run `recarto init` to move hooks that an older Recarto set up to run
through PowerShell.

The generated OpenCode plugin works with both OpenCode 1.x and OpenCode 2.x (its
default export carries the 2.x `setup` entrypoint and the 1.x `server` one), so it
keeps working across an OpenCode upgrade. OpenCode 2 does not load plugins written by
older Recarto releases: re-run `recarto init` once to regenerate it. The MCP entry is
written in the 1.x shape both read, unless your `opencode.json` already uses 2.x's
native `mcp.servers` map — then it goes there. Auto-detection also finds OpenCode 2's
`opencode2` executable.

For **Antigravity CLI (`agy`)**, `recarto init` marks the enabled subset of
`get_task_context`, `search_graph`, `search_content`, `get_code_snippet`,
`recall_memory`, `record_memory` and `record_bug` as eager. Other tools load on
demand. With `--core` the eight core tools (`get_memory` included) are eager and
no extra tools are registered; with `--task-only` only `get_task_context` is eager.
`--agent antigravity` aliases `agy`. User installs write
`~/.gemini/AGENTS.md` and leave `~/.gemini/GEMINI.md` untouched. The CLI has no
hook for `/compact`, `/clear` or `-r` resume. Its Stop hook has no human-only
message channel when allowing stop.

For noninteractive `agy --print`, a tool that needs confirmation can be
declined even when the process exits successfully. Check the structured
result's `denied_actions`. A runner can supply [Antigravity permissions](https://antigravity.google/docs/permissions/?tab=cli)
for the current session, for example
`--settings '{"permissions":{"allow":["mcp(recarto/get_task_context)"]}}'`.
Recarto leaves permission decisions to the host.

After `init`, **restart your agent** (Claude Code, OpenCode, Copilot CLI or Antigravity CLI) so it
picks up the new MCP server and hooks. Verify the MCP server is connected with your
agent's own command — e.g. `opencode mcp list` or `copilot mcp list` should show
`recarto`.

## Usage

Day to day you don't call Recarto directly; your agent uses the MCP tools and the
hooks fire automatically. The CLI is available for inspection and scripting:

```
recarto config            turn features on or off (interactive; or list|enable|disable|path)
recarto licenses          print Recarto's licence and the third-party notices
recarto status            repo id, branch, store size, indexed worktrees, memory counts, ledger
recarto doctor            health checks (db, WAL, integrity, git) (--quick: faster integrity check)
recarto remember <kind>   record a memory (--title --body --files --symbols --tags --pin --global --allow-secret)
recarto forget <id>       hard-delete a memory by id
recarto recall [hint]     ranked, budgeted recall (--files --symbols --kind --limit --budget)
recarto bug add|search    record or search bug memories (add accepts --allow-secret)
recarto memory show       render all active memory as markdown (--branch)
recarto memory rate       rate a memory: rate <id> <verified|noisy|outdated|incorrect> [--reason "..."] [--allow-secret]
recarto memory disputed   list active disputed memories (--include-drifted)
recarto index             build/refresh the code graph for this worktree
recarto index --force     check every source file by content and resolve calls again
recarto graph languages   list language IDs, file extensions and special filenames
recarto graph <sub>       query the code graph (context|impact|search|grep|refs|callers|callees|impls|annotated|outline|arch|query|snippet)
                          graph search [--symbol=Name ...] <concept words>  (candidate-guided)
                          graph impls <Type> [--super]  (implementations/subtypes; --super for supertypes)
                          graph annotated <Attribute>  (symbols decorated with [Attribute] / @decorator)
                          graph outline <file>  (a file's symbols/signatures/lines, instead of reading it)
recarto compact           prune/decay memory + drop the graph of dead and unused worktrees (--force --dry-run --budget-tokens --vacuum --clusters [--min-sim])
recarto warm              index this worktree and the served repos, drop dead and unused worktrees' graphs (session start runs it in the background)
recarto repair            rebuild a corrupt store, salvaging memories (--path <store.db>)
recarto serve             run the MCP server over stdio (used by the agents)
recarto serve --core      offer the 8 core code and memory tools to cut schema tokens
recarto serve --task-only offer just get_task_context for clients with native file tools
```

### A smaller MCP tool list

Recarto offers two reduced MCP tool catalogues alongside the full default:

- **`--core` (8 tools — recommended for clients that load every tool schema up front, such as OpenCode and Copilot CLI):** keeps code navigation and read/write memory (`get_task_context`, `get_code_snippet`, `search_content`, `search_graph`, `recall_memory`, `get_memory`, `record_memory`, `record_bug`) while cutting MCP input-schema tokens by ~57% (`4,028 → 1,743` `o200k_base` tokens; `10,032 → 4,365` wire tokens). Requires `graph-tools` or `memory-tools` (recording requires `memory-write`, as usual).
- **`--task-only` (1 tool — read-only):** exposes only `get_task_context` for clients that rely on native file tools and do not need to record or inspect memories through MCP. Requires `graph-tools`.

For example, to install the 8-tool core catalogue across your clients in this checkout, run:

```sh
recarto init --agent claude,opencode,copilot,agy --scope repo --core
```

Or for the single-tool read-only profile:

```sh
recarto init --agent claude,opencode,agy --scope repo --task-only
```

`recarto init` writes the matching `recarto serve` flag (`--core` or `--task-only`),
pass-through hook flags (so hooks never point at unregistered tools) and shortened
managed instructions. Use the same option for clients sharing a repository's
`AGENTS.md`, and repeat it when re-running `init`. To restore the full catalogue,
run the same `init` command without `--core` or `--task-only` and restart the clients.

With `--task-only`, pass the original question as `task` with `evidence="auto_v1"`
to `get_task_context` and use the returned file and line to check any gap. Existing
indexing, sync and hook settings still apply in both profiles. In
local trials with Qwen,
one tool reduced prompt size but sometimes lost correct answers, whereas live trials
with `--core` cut end-to-end tokens per solve by 32–38% while matching or exceeding
full-catalogue solve rates.

## Finding code by intent

Ask `get_task_context` about the behavior you want to understand. It can return
the relevant definition, tests and a previous fix in a single call. Use
`search_graph` for a ranked list of definitions with signatures.

```sh
recarto graph context 'How do refunds work?'
recarto graph context refunds --overview
recarto graph context 'Where do we retry a failed payment?' --include-snippet
recarto graph context 'Which classes implement IPaymentGateway?'
recarto graph context 'Who calls Payment.Retry?'
recarto graph context 'What does Payment.Retry call?'
recarto graph search 'Which function removes expired reservations?'
recarto graph search --lang=rust 'Worker::run'
```

For an experimental overview, pass `{"task":"refunds","overview":true}` to
`get_task_context` or ask `How do refunds work?`. Recarto looks for the
main declaration, shared operations and code that calls them. It fits
up to five locations first. When the index links them, `calls` points
to the actual call sites. To check a missing step, pass the row's `caller`
as `symbol` and `path` as `file` to `get_code_snippet`. A specific question
like `How do refunds work after a timeout?` keeps the timeout in the search.

For a question with several steps, name the subject and the actions you
need to understand. For example, try `How does a frame get decoded and
verified?`. Recarto looks for implementations of each step and code that
calls them together. It can return up to two call sites between the
ranked definitions. A shared receiver or a similar name alone never
establishes a call. Static analysis can miss dynamic dispatch.

Use `include_snippet=true` to request the whole leading definition if
it fits alongside the locations. For source from multiple steps or a
large function, try [source passages](#trying-source-passages).

A named subject takes priority, including qualified names such as `Worker.run`.
Quote an identifier in backticks to distinguish it from a product name.
If a task names a source file, Recarto can rank definitions inside it. When
several definitions tie for the requested name, `get_task_context` returns
alternatives with versioned references. Pass the chosen `ref` as the `symbol`
argument of `get_code_snippet`, `trace_call_path`, `find_implementations` or
`analyze_impact`.

For an explicit call question about one symbol, task context returns up to
four direct calls in place of indirect test suggestions. Each row names the
caller and callee and points to the call site in the caller. A question
like `Which tests call Payment.Retry?` filters to test callers before taking
the first four results. Only medium and high confidence bindings appear.
Use `trace_call_path` for longer chains and weaker candidates, or
`analyze_impact` for tests that exercise the code indirectly.

For `Where is X defined?` Recarto looks for the declaration. For
`What implements X?` or `What does X extend?` it follows direct type
relationships. Use `find_implementations` for a larger page or to select
a specific type by `ref`. A response with `match=name` has an unresolved base.
For Go, `match=methods` means `T` implements the interface and
`match=pointer_methods` means it requires `*T`. See the [language coverage limits](docs/languages.md).

For behavior questions, Recarto searches names, declarations, paths and
nearby documentation. BM25 finds candidates. Recarto scores how much of
the question each one covers, including common abbreviations and compound
names. For longer questions MiniLM can rerank 12 short descriptions.
If the question has little overlap with the code, Recarto can also search
the checkout by meaning. It scores compact records built from names, owners,
paths and documentation, then checks up to 32 candidates with MiniLM.
Both passes run locally. Recarto stores token IDs and normalization data
for that search. It keeps prompts out of the index.

When declarations and calls give a weak explanation, Recarto can use its
file index to check up to 24 relevant files. It verifies the current file
hashes, then combines the ranks of matching function bodies and declarations.
Prompt hooks use code-shaped names and paths.

If the vocabulary differs too much, a search can miss relevant code. Try
the names you expect, or use `search_content` for a string in a function
body. The following MCP arguments give `search_graph` two candidate names.

```json
{"query":"How do we convert an address to coordinates?","candidate_symbols":["Geocode","AddressLookup"],"limit":4}
```

Treat suggestions as guesses. For a prose question, ask for at least two
results so Recarto has room for both the independent lead and a suggestion.
`match="candidate"` identifies a suggested name outside the independent lead. For a known
name, look it up directly. Add a separate sentence like `Exclude tests.`
to leave out recognized test definitions.

You can also supply up to eight likely API names with a prose question in
`get_task_context`. Keep the question intact. For example, an agent
with a guess about the vocabulary could send

```json
{"task":"How do we convert an address to coordinates?","candidate_symbols":["Geocode","AddressLookup"],"evidence":"auto_v1"}
```

Task context checks the exact, case-sensitive spellings against the selected
repositories and the question. If room remains, it can append one unambiguous
location marked `match="candidate"`. Verify it before relying on it.
Guesses never displace the ordinary results or bring in snippets, tests,
calls or memories. Omit them for precise lookups, history or settings.

### Looking up settings

Give `get_task_context` the original question. Include the build target or
manifest path when different components might pin different versions.

```json
{"task":"Which version of Pebble is pinned in images/Dockerfile.worker? Which tests guard it?"}
```

Read `matches` for a verified setting, its path, line and optional enclosing
scope. Equal candidates can come from different workspaces or manifests.
A `reference` or `test_reference` identifies a textual use. Check it before
inferring runtime behavior. Ask about a recorded decision when you need
the rationale. Recarto keeps the current value separate from the record.

For a question asking for a specific count, duration or field,
`get_task_context` can leave out short notes with no sign of that detail.
A related note can still describe a different property. Check the excerpt
and use `get_memory` for the full record or `recall_memory` for a broader
search. Asking explicitly for history keeps those related suggestions.

The lookup covers common declarations in Dockerfiles, package manifests,
JSON, YAML, TOML, XML and properties files. It reads a bounded set of live
files, skips sensitive values and does not execute build tools or resolve
environment overrides. `notes` and `truncated` signal incomplete evidence.
Use `search_content` for a wider text search when the declaration is missing
or generated.

### Trying source passages

For a mix of navigation and behavior questions, pass `evidence="auto_v1"`.
Recarto can return a short definition location, one verified body, a pair
of related statements or a passage with other ranked locations. Additional
locations can guide a follow-up read. Only a call inside a displayed passage
can connect it to another step. A feature map keeps its graph format.

```json
{"task":"How does the client handle redirects?","evidence":"auto_v1"}
```

Use `evidence="passages_v1"` to focus on source, such as a guard in one
method and the exception raised by another. With Python Requests indexed,
try these arguments to `get_task_context`.

```json
{"task":"Why does `Response.ok` return false for a 404 and which exception is caught?","evidence":"passages_v1","token_budget":550}
```

The same lookup works from a shell.

```sh
recarto graph context 'Why does `Response.ok` return false for a 404 and which exception is caught?' --evidence=passages_v1
```

- A `snippet` contains a whole definition. It can include an adjacent
  comment explaining a rule. `line` locates the declaration and an
  earlier `start_line` locates that comment. An `excerpt` contains a
  smaller block. Cite its `path` and `start_line` through `end_line`.
  To check omitted branches, pass its `ref` as `symbol` to `get_code_snippet`.
- For a process question, Recarto can pair two blocks that explain
  different steps. A `calls` row for the pair requires the call site in
  the displayed code. A location without source is a lead to investigate.
- For a unique named subject Recarto can include a second definition.
  `calls` gives the indexed call site when it fits. `relation="same_owner"`
  only means the definitions share a parent. Check the code before
  inferring a runtime connection. In `auto_v1`, if a short entry point
  delegates to a wrapper, Recarto can show one more operation when the
  calling statement matches the question and both call sites fit.
- When you name a type, `relation="member"` can point to an operation
  that explains the behavior. For example, try “What does `Vec` return when I
  pop an empty vector?” with the Rust standard library indexed. Check
  the call site separately if the question is about a caller.
- For a name with several definitions, Recarto can show short passages
  from all of them together. Check the file, signature and `ref` before
  choosing one. If the set is incomplete, narrow the request.
- An excerpt can include a nearby assignment used in the next condition.
  This is a syntactic clue. Check the surrounding code for other bindings.
- For a location question with one quoted message, check `matches`.
  This scan has time, file and byte limits. Use `search_content` directly
  when you already know the literal or need a wider search.
- `truncated=true` can mean an excerpt was used or another result was
  omitted, even with budget left. Check `notes`. You may get only
  locations when the source can't be verified or a complete statement
  won't fit. Narrow an ambiguous name first. Structural overviews,
  explicit test requests and relationship questions keep their existing
  formats. Verify historical decisions and fixes against current code.

Omit `include_snippet` with either evidence mode. Without these flags,
task context favors locations for code questions. A ranked alternative
alone cannot bring in unrelated memories. Named subjects, overview entries
and selected passages can each have their own history. A note on the
same topic may leave the requested detail unanswered. Read it with
`get_memory` when you need the original wording.

If a page answers only part of the question, identify the missing
fact before spending more tokens. For a method pair, check the other
method in the same file. For a returned constant, look up its declaration.
On the public agent tasks,
increasing the initial budget from 550 to 1,000 added no answers.
A targeted read sometimes
found the missing code.md).

## Working within a token budget

When the answer is already in the conversation, skip the lookup. When you need
a definition, a likely test and the reason for an earlier fix, start with
`get_task_context`. The following MCP arguments request the top matching body
and up to 550 estimated tokens in total.

```json
{"task":"Review Invoice.ComputeTotal and its tests","include_snippet":true,"token_budget":550}
```

You can also run the same queries without an agent. Both commands print JSON.

```sh
recarto graph context 'Review Invoice.ComputeTotal and its tests' --include-snippet
recarto graph impact Invoice.ComputeTotal --depth 2 --token-budget 500
```

| Need | Tool | Default estimated tokens |
|---|---|---:|
| Matching code, changes, likely tests and history | `get_task_context` | 550 |
| Inbound uses and related test code | `analyze_impact` | 800 |
| Source for a definition or batch | `get_code_snippet` | 2,000 |
| Definition, text or structured search | `search_graph`, `search_content`, `query_graph` | 1,500 |
| References, call paths, subtypes or annotations | `find_references`, `trace_call_path`, `find_implementations`, `find_annotated` | 1,500 |
| File structure, modules or recent changes | `get_file_outline`, `get_architecture`, `get_graph_delta` | 1,500 |
| Ranked history, fixes or recent memory previews | `recall_memory`, `search_bugs`, `list_memory` | 1,500 |

These tools accept `token_budget` (minimum 32). Recarto estimates the compact
JSON response, including escaping, metadata and results from all contributing
stores, at 3.8 bytes per token. Actual costs depend on the tokenizer and host.
An explicit budget reports `budget_used`. A response too small to hold required
metadata or one indivisible row may ask for a larger budget.

- Check `truncated`, freshness notes and any limit hints before assuming
  completeness. Use `offset + count` as the next offset for `search_content`,
  `get_file_outline` and `list_memory`. If `per_file_capped` is true, raise
  `max_per_file` and start the text search again. For other lists narrow the
  query or increase the budget and result limit.
- To choose a precise definition, request `include_refs=true` in `search_graph`
  or use a candidate's `ref` as the `symbol` in `get_code_snippet` or
  `analyze_impact`. Re-search a stale ref. A name can return multiple overloads.
  When a snippet has `next_cursor`, repeat the same single-symbol request with
  that value as `cursor`. Concatenate the returned text in order. Restart if
  the source changes. Fetch `skipped` batch entries individually.
- Treat tests and impact paths as static evidence. A reported location may be
  a helper in a test file. Verify dynamic calls and weak paths with
  `find_references`, whose `match` distinguishes resolved, name-only and text
  hits. Run the tests before relying on coverage.
- Use `get_memory` by ID for an entire note, including code anchors and a
  recorded root cause. A preview with `body_truncated` is partial.
  `record_memory` and `record_bug` save durable knowledge. Anchor fixes and
  decisions to the relevant files or symbols. Record preferences only when
  they apply to future work. Use `rate_memory` to verify or dispute an entry,
  `complete_todo` to close work and `forget_memory` to remove errors.
  `report_recarto_issue` sends Recarto feedback to the maintainer's queue.

## Turning features on or off

Every feature is on by default. Run `recarto config` in a terminal to switch them:
↑/↓ to move, space to toggle, `a` to turn everything on, `q` to quit. Each change is
saved at once and applies to new agent sessions.

The agent instructions `recarto init` writes name only the MCP tools that are on.
After you switch `memory-tools`, `todos`, `graph-tools` or `issue-reports`,
`recarto config` asks you to re-run `recarto init` (same agent, scope and tool options)
to update them.

```sh
recarto config                            # interactive; prints the list outside a terminal
recarto config list                       # every feature, its state and what it does
recarto config disable todos stop-nudge   # or enable
recarto config path                       # where the file lives
```

The features cover the session-start context, the hints while working (bug warnings,
todos, search and shell hints, …), the end-of-turn reminder and nudge, the MCP tool
groups, and background work such as sync and compaction. A new feature shows up in
`recarto config` on its own, switched on.

The file is `~/.config/recarto/config.toml` (`%AppData%\recarto\config.toml` on
Windows, `~/Library/Application Support/recarto/config.toml` on macOS);
`RECARTO_CONFIG` points elsewhere. It holds `feature = true|false` lines and `#`
comments, so you can edit it by hand: a feature left out is on, and saving from
`recarto config` keeps your comments and layout.

```toml
# Session start
session-memories = true  # Inject the most relevant memories for this branch
code-map = false         # Add a map of the codebase's modules
```

A misspelled feature or a value other than `true`/`false` is reported with its line
number by `recarto config` and `recarto doctor`; hooks skip the bad line.
`RECARTO_SEMANTIC=0` and `RECARTO_AUTO_REPAIR=0` still turn those features off too.

## Memory quality, secret filtering and consolidation

- **Rating and disputes:** Agents rate memories with the `rate_memory` MCP tool (`verified`, `noisy`, `outdated`, or `incorrect`, with an optional inline replacement), and humans can run `recarto memory rate <id> <verdict>`. Non-pinned memories with active disputes from distinct sessions auto-archive at `RECARTO_DISPUTE_ARCHIVE_THRESHOLD` (default `2`; non-positive or invalid values fall back to `2`). Run `recarto memory disputed` to list active disputed memories, or `recarto memory disputed --include-drifted` to include memories whose anchored symbols changed in the code graph.
- **Secret filtering:** Write-time secret scrubbing is on by default (`secret-filter` in `recarto config` / `config.toml`) and blocks credentials from entering memory or feedback writes. Pass `--allow-secret` to `recarto remember`, `recarto bug add`, or `recarto memory rate` to override a false positive for one write.
- **Consolidation:** Run `recarto compact --clusters` (with optional `--min-sim`) for a read-only report of related memory clusters; `--clusters` never prunes or modifies the store. `record_memory` accepts `supersedes_ids` to replace multiple memories atomically.

## Read notices

After a file read (Claude Code's `Read`, OpenCode's `read`, Copilot's `view`, `agy`'s `read_file`), Recarto adds the file's anchored notes and at most two notices:

- **Repeat read** (`repeated-reads`). Added when every line the read returned came back in earlier reads of the same file in this conversation, and the file has not changed since. It names the lines when the read returned only part of the file. Once a file changes, reads of its old content no longer count. A read whose lines Recarto can't tell gets no notice. That includes Claude Code's own "file unchanged" reply when the agent repeats its last read.
- **Large file** (`large-reads`). Added once per conversation, on the first whole-file read of a file with indexed symbols that returns at least 2,000 estimated tokens (`RECARTO_LARGE_READ_TOKENS`). It points to `get_file_outline` and `get_code_snippet`, while a Recarto MCP server runs for the repo (see [Tool pointers](#tool-pointers)). A read is whole-file when it asked for no line range, even if the host cut the output short, or when the lines it returned cover the whole file. A read of part of a file never gets it.

On a read, an edit or a shell view, a bug note shows the title, the first 200 characters of the fix and, with `memory-tools` on and a Recarto MCP server running for the repo, the `get_memory` call that returns the whole text. Titles longer than 160 characters are cut in these notes, in the session-start memory list and in its list of recent bugs. In these notes, in search hints and in the list of recent bugs, a memory without a title shows the first line of its body instead, cut the same way; "…" marks a cut line or a body with more lines.

`recarto status` counts the notices added under `repeated_reads_blocked` and `large_reads_nudged`. On OpenCode, re-run `recarto init` after upgrading so the plugin passes the read's line range.

## Conversations, compaction and resume

Recarto records what each conversation has been given: the lines it read, the notes it was shown (bugs, do-not-repeats, decisions, learnings, todos), the searches that got a hint, and the one-time large-file and shell-search nudges. The repeat-read notice and the once-only notes and hints follow this record.

- **Subagents.** On Claude Code the main agent and each subagent have their own record, told apart by the hook input's `agent_id`. An OpenCode or `agy` subagent runs in its own session (`conversationId` on `agy`). Copilot CLI hooks don't name subagents, so a session there has one record.
- **Compaction.** When Claude Code compacts a conversation, Recarto forgets its reads, notes and searches: a file read before the compaction gets no repeat-read notice, and its notes are shown again. The one-time nudges are not repeated.
- The Stop hook's capture nudge counts the edits of the whole session.

What session start adds, by its `source`:

| `source` | Added |
|---|---|
| `startup`, `fork` (Claude Code); `new`, `startup` (Copilot CLI); none (OpenCode) | The full block: memories, code map, changes since the last session, recent bugs, served repos and the record reminder. |
| `clear` | The full block. If the session id stays the same, Recarto first forgets the record, as for `compact`. |
| `compact` | The full block, after forgetting the conversation's reads, notes and searches. Its memories count as shown again. |
| `resume` | Only the memories the block would show that the conversation has not been shown yet, such as ones recorded or synced since, in the block's format and budget. Nothing when there are none. A session Recarto has no record of gets the full block. |

Every session start syncs memories, imports the team snapshot and compacts memories, whatever the source. A full block then shows the code map, or one line in its place:
- A worktree with no files Recarto indexes shows neither. When the last indexed file stays on disk but git stops listing it (untracked and ignored), the old map still shows until the background index after that session start drops the file.
- A worktree with code whose index has never finished gets its first index: session start starts it, or joins the process already indexing it, and waits up to 2 seconds. If the index finishes, the block shows the map. If it is still running, the block says the code graph is still being indexed, and the index goes on in the background. If it failed or could not start, the block says the code graph is not built yet; the next session start tries again.
- A worktree whose index finished once never waits. It shows the last finished map, even when it is out of date, or says the graph is still being indexed while a new index of it runs.

The block's memories are ranked against the graph as it stands when the wait ends. After writing its block, session start starts `recarto warm` in the background. It brings the code graph of this worktree and the `RECARTO_REPOS` repos up to date and drops the graph of dead and unused worktrees. It leaves out a worktree the session start already made its attempt at, so a session start makes one index attempt per worktree. The hook does not wait for it. While another process writes to the store, session start does not wait to sync, import the snapshot, compact or update statistics; the next session start does. A `resume` of a conversation Recarto knows never waits. Changes made outside a session (a pull, a branch switch) show under recent changes from the next session start. OpenCode's plugin runs session start once per session.

In a folder outside git that holds no code, while `RECARTO_REPOS` serves repos, the block shows those repos instead of the folder; see [Session start in a folder without code](#session-start-in-a-folder-without-code). There the first-index wait is one shared 2-second wait for all served repos, and a repo whose index is still running or failed gets its line, naming it.

## Tool pointers

Hooks name each tool they point at as a recarto MCP tool. They point at a tool only while a `recarto serve` runs on this machine for the repo: started in any of its worktrees, or serving the repo through `RECARTO_REPOS`. Without one, hints and notes keep their symbols, bugs and notes and leave out the pointer, and the large-file, shell-search and Stop nudges and the Stop reminder are skipped and not counted as given. A server that exits or crashes stops counting once its process has ended.

`recarto serve` also returns a short usage text in its `initialize` reply, naming only the tools that are on.
Hooks installed with `recarto init --task-only` keep the source locations
and notes, and omit reminders to use unavailable tools. This also applies
when another client has a full server open in the same repository.
Rerun the same `init` command at the original scope to upgrade older hooks.
For a manual setup, pair `serve --task-only` with `hook <event> --task-only`.

## Prompt hints

Claude Code uses `UserPromptSubmit`, OpenCode uses its prompt and conversation
hooks, and Antigravity uses the first `PreInvocation` of a turn. Upgrade the
binary, rerun `recarto init` at the original scope and restart the agent.
Copilot CLI keeps its existing search and file hooks.

A prompt naming a symbol like `Invoice.ComputeTotal`, `Tax::from_order` or
`flush()`, or a relative source path, can add up to four matching locations and
two anchored notes. The hint is limited to 1,100 bytes. The local lookup
uses the existing index with a 350 ms query timeout. It skips slash commands,
prompts over 32 KiB and prompts flagged by the secret filter. Ordinary prose
does not trigger a broad search. Recarto remembers a hash of the locations
shown to each conversation and discards the prompt. Turn these hints off with
`recarto config disable task-context`. Explicit MCP queries remain available.

## Search hints

After a Grep or Glob call, or a shell search, Recarto lists the symbols the search names and their known bugs (`search-hints`).

- **Symbols.** A symbol is listed when an identifier in the pattern is exactly its name or qualified name, case included (`handleAugment`, `Engine.Recall`).
  - Part of a longer identifier, a file name or path (`AGENTS.md`, `internal/agents`) and regex syntax (`\b`, `\s`, `.*`) name nothing.
  - A file-name glob names its stem (`*Widget*.go` names `Widget`); a stemless glob like `*.go` names nothing.
  - At most 5, product code before tests and fixtures.
- **Bugs.** A bug is listed, one line with its title, at most 2, when all of these hold:
  - it is anchored to a listed symbol or to the file that defines one;
  - Recarto's branch check does not flag it as referencing code missing from this worktree;
  - this conversation has not been shown it.
- **Scope.** A search that names paths lists symbols and bugs only from the served repos (this worktree and the `RECARTO_REPOS` repos) its paths lie in or contain. A path counts where its symlinks lead: through a link into a served repo it is inside that repo, and through a link that leads outside them it is outside. If all its paths lie outside them, it adds nothing and does not count as a repeat. A search with no path covers every served repo.
- **Size.** A search that names no symbol adds nothing. One tool call adds at most 800 characters of hint, however many searches it runs.
- **Repeats.** A pattern that already got a hint in this conversation, from the shell or Grep/Glob, adds nothing. `recarto status` counts these under `repeated_augments_blocked`.

On OpenCode, re-run `recarto init` after upgrading so the plugin passes the Grep and Glob path.

## Shell searches and file views

Claude Code's native macOS, Linux and WSL builds (2.1.117 and later) have **no Grep or
Glob tools**. Claude searches with `grep`, `rg` and `find` in its Bash tool, and views
files with `cat`, `head`, `tail` or `sed -n`. Those calls never reach a Grep/Glob or Read
hook, so Recarto reads the shell command instead. OpenCode's and Copilot's agents shell
out too, although those hosts keep their dedicated tools. Recarto reads the commands of
Claude Code's `Bash` tool, OpenCode's shell tool (`bash`, or `shell` in 2.x),
Copilot's `bash` tool, and `agy`'s `run_command` tool. These run in a POSIX shell: bash, sh, zsh, or Git Bash on Windows.

| Command | What Recarto adds |
|---|---|
| `grep`/`egrep`/`fgrep`, `rg`, `ugrep` or `git grep`, searching a directory or the repo | The search hint the Grep tool gives for the same pattern (see [Search hints](#search-hints)). |
| `find`/`bfs` with `-name`, `-iname` or `-path` | The search hint the Glob tool gives. The glob is reduced to its identifier stem; a stemless glob like `*.go` gives nothing. |
| `cat`, `head`, `tail` or `sed -n` printing files, or a grep over named files | The files' anchored bugs, do-not-repeats, guidance and todos. |

How it reads them:

- **Chains and flags.** Commands are found anywhere in `&&`, `;` and `|` chains. Flag
  values (`-A 3`, `-t go`, `--include=*.go`) are never taken for patterns, and every
  `-e` pattern is searched.
- **Paths.** Paths resolve against the shell's working directory, including after a
  leading `cd` and OpenCode's `workdir`. Absolute, `~`-based and Git Bash `/c/…` paths
  work too.
  - A file in a `RECARTO_REPOS` repo surfaces that repo's memories.
  - A file outside every served repo surfaces nothing.
- **One hint per line.** The searches of one command line share one hint and its 800-character cap. The shell-search nudge and the notes of printed files come on top.
- **Nudge.** A conversation's first shell search also points the agent at `search_content`
  and `search_graph`, once per conversation, while a Recarto MCP server runs for the repo.
- **Dedup** works as for the tools. A pattern searched again, by the shell or by
  Grep/Glob, adds nothing. A memory already shown at
  session start, by a Read or by an earlier view is not shown again in the same conversation.

Recarto adds nothing to:

- commands that filter another command's output, like `ps aux | grep foo` and
  `go test ./... | grep FAIL`, or that aren't `git grep`, like `git log --grep fix`;
- builds, tests, git, and anything else that neither searches nor prints a file;
- writes and edits: searches and views whose output goes to a file (`cat > f <<EOF`,
  `rg Foo > out.txt`, `cat f | head > g`, `{ cat f; } > g`), `sed -i` and scripts.
  The code graph catches up with shell edits through its freshness check on the next
  graph query. Claude Code's `tool_response.bashEditDiff` is not read;
- PowerShell and cmd: Claude Code's `PowerShell` tool, Copilot's `powershell` tool, and
  OpenCode's shell when it runs PowerShell or cmd. On Windows these hosts keep their own
  grep/glob/read tools, which Recarto hooks;
- searches whose paths all lie outside every served repo, like `rg Foo ~/other-project` or
  `find /tmp/x -name '*Foo*'`, not even the nudge. A search path built from a variable
  counts as no path;
- a command it cannot parse.

Shell views are not counted as reads, so they get no repeat-read notice, large-file
nudge or read count. Recarto never blocks or rewrites a command and never changes its
output; it only adds the hint.

Each host starts Recarto only as often as it has to:

- **Claude Code** runs the shell hook only when a command runs one of the commands above
  (one hook per command, each with an `if` filter).
- **OpenCode**'s plugin checks the command before it starts Recarto.
- **Copilot** filters by tool name only, so every `bash` call starts Recarto. Any other
  command returns as fast as a hook with nothing to do.

## Verify it's working

After `recarto init` and restarting your agent, sanity-check the install.

**Linux / macOS**

```sh
recarto version
recarto doctor            # health checks — every line should read [ok]
recarto index             # build the code graph for this worktree
```

**Windows (PowerShell)**

```powershell
recarto version
recarto doctor            # health checks — every line should read [ok]
recarto index             # build the code graph for this worktree
```

`recarto doctor` checks the store (WAL, integrity, schema), git identity and
`RECARTO_UNUSED_WORKTREE_DAYS`, and exits non-zero if any check fails — so it doubles as a smoke test in scripts and CI. The full
integrity check can take minutes on a large store; `recarto doctor --quick` runs the
faster quick check instead. On Windows it warns when the Claude Code on PATH is too old
for Recarto's hooks.

Run `recarto status` after a few sessions to see how agents use Recarto.
The counters are cumulative for the local store.

- `memories_recalled` counts delivered memories. `recall_misses` counts requests
  with no delivered memory. Neither measures whether the advice was correct.
- `recall_tokens_injected` estimates the text delivered by memory recall.
  The local ledger also groups displays by channel and field, for example
  `recall_task_cause` for a bug cause in task context. Display counts don't
  affect trust or eviction. A requested recall can refresh last use.
  A suggestion in task context or session startup leaves last use alone.
- `reads` and `repeated_reads_blocked` track reads and duplicate notices.
- `graph_index_runs` counts indexing runs. `graph_queries` tracks graph lookups.
- `graph_tokens_saved` estimates how much source text was omitted when an agent
  received a snippet instead of reading its whole file. A batch counts each
  file once. Paging counts the whole definition once on the first page.
  This estimate excludes tool metadata, prompts and model responses.
- `live tokens N / 250000` shows how full the active memory budget is.

**Is it fast?** Recarto has no built-in timing, so measure the two heavy operations —
the graph index and recall — directly. Hooks are exit-0 CLI calls, so their latency is
essentially these two (post-edit reconcile + session-start injection; session start waits at most 2 s for a first index and otherwise indexes in the background):

A large Git checkout can spend much of each lookup checking for edits.
Recarto can reuse [Git’s untracked cache](https://git-scm.com/docs/git-status#_untracked_files_and_performance)
at the worktree root if Git already has it enabled. Recarto leaves the Git
setting alone and checks individual files inside new directories.

**Linux / macOS**

```sh
time recarto index
time recarto recall "auth flow"
```

**Windows (PowerShell)**

```powershell
Measure-Command { recarto index }
Measure-Command { recarto recall "auth flow" }
```

## How it works

- **One store per repo** in a global cache (`~/.cache/recarto/<repo-id>/`), shared
  across all worktrees; the repo id comes from `git rev-parse --git-common-dir`.
  Records are branch/worktree-tagged. A running MCP server follows branch
  switches in each served worktree for memory reads and writes. History
  from another branch can still help explain a decision. Task replies
  flag it for verification against current code unless a higher-priority
  warning already applies. Global and workspace notes stay branchless.
- **SQLite is the single source of truth** (pure-Go `modernc.org/sqlite`, WAL);
  markdown is on-demand export only.
- **No daemon.** Hooks are pure exit-0 CLI invocations; the code graph reconciles
  in a background process that session start starts (`recarto warm`), on a graph
  query, and incrementally on each edit. One process at a time indexes a worktree.
  An edit made while another process indexes the worktree is left to that
  process; once indexed, its change counts in the recent changes of the session
  that made the edit, and the next session start that finds it indexed shows it.
  `recarto index`, `recarto graph` and the MCP server wait for it; `recarto warm`
  leaves the worktree to it. A `recarto warm` run stops after 30 minutes, and the
  next session start continues its work. A session start in a worktree whose index
  never finished waits up to 2 s for it.
- **Hooks start fast.** A hook decodes its payload first and opens only what that
  event needs; one with nothing to act on exits at about the cost of a bare process
  start. The git identity is remembered in `<cache>/gitctx/` and re-resolved when the
  checkout's HEAD changes. Measurements: `docs/validation/2026-10-22-hook-startup.md`.
- **Worktrees.** Each worktree has its own copy of the code graph in the shared store.
  The copy is dropped when the worktree's directory is gone, or when Recarto has not
  been used in it for 7 days: no session, hook, graph query or `recarto index`.
  `RECARTO_UNUSED_WORKTREE_DAYS` sets the number of days (up to 36500); `0` keeps
  unused worktrees. An invalid value keeps them too, while deleted worktrees are
  still dropped; `recarto doctor` and `recarto compact` report it. Memories, bugs and todos stay. The next session or graph query in
  that worktree indexes it again. Session start and `recarto compact` drop them;
  `recarto compact --dry-run` lists what it would drop, and `--vacuum` compacts the
  search indexes and returns the freed space to the OS. `recarto status` shows the
  store's size and how many worktrees it indexes.
- **Languages.** Recarto ships Tree-sitter grammars for 34 language IDs, including
  Rust, Go, C#, F#, Java, C++, Python, TypeScript, TSX, Vue and Svelte.
  Run `recarto graph languages` anywhere to list them. See
  [language coverage](docs/languages.md) for examples and limitations.
- **Upgrading.** Schema 39 rebuilds each worktree's derived code graph once on
  next use. Saved memories, bugs and todos are preserved. Run `recarto index`
  in a checkout to do the rebuild ahead of its first query.

## If the store gets corrupted

A SQLite file can be damaged by things outside Recarto's control — a host crash
mid-write, a disk error, a backup tool or antivirus rewriting the cache. The symptom
is `database disk image is malformed (11)`: often reads keep working for a whole
session and the first write is what fails, because the damage sits in pages a read
never touches.

Recarto repairs itself:

- **On open.** A store that fails to open is rebuilt automatically, and the session
  continues.
- **At `recarto serve` startup.** Once the server has answered the client, a
  `PRAGMA quick_check` runs, at most once per `RECARTO_QUICKCHECK_INTERVAL` (default
  `24h`; `0` disables it). A store that opens and reads fine but is damaged
  underneath is then repaired *before* the session's first write. That server's tool
  calls wait for the check or repair, and after 10 s fail with a message to try
  again. One process checks a store at a time. A check cut short (the session closed
  or was killed) is not retried for an hour. Hooks and incremental index commands
  skip the check.
- **Before the first `recarto index`.** The same check runs on the primary store
  before loading its first code graph. A server started immediately afterward
  shares that result. Foreground indexing also lets Git cache file timestamps
  unless you set `GIT_OPTIONAL_LOCKS=0`. Background indexing and individual
  queries leave Git's index alone.
- **After replacing files with preserved timestamps.** On Linux and macOS
  Recarto also checks the inode and status change time of files that Git
  reports as dirty and of files seen during indexing. Changes can still
  escape detection on a coarse filesystem or when Git omits a path.
  If a definition is missing or a snippet still says the file changed,
  run `recarto index --force` in the affected checkout. This reads all
  eligible files, reuses unchanged declarations and resolves links again.
  It can take longer than a normal refresh.
- **On demand.** `recarto repair` rebuilds this repo's store; `recarto repair --path
  <store.db>` targets any other one (the workspace or feedback store, another repo's
  cache). It has no corruption precondition, so it doubles as "rebuild my store,
  keep my memories".

A repair never edits the damaged file. It builds a replacement next to it, salvaging
row by row everything unregenerable — memories, their refs and MinHash bands,
counters, sessions, sync tombstones/outbox and graph deltas — verifies the result on a
fresh connection, and only then swaps it in. **The code graph is deliberately not
salvaged:** it is derived from your source, and the next session reindexes it.

The damaged file is renamed aside to `<store.db>.corrupt-<timestamp>` (with its
`-wal`/`-shm`), never deleted; quarantines older than 7 days are pruned, and the
newest is always kept. `recarto doctor` reports the last repair and its per-table
salvage counts. If HTTP sync is configured, the next sync re-converges anything
salvage could not recover.

A write that hits corruption *during* a session is not repaired in place — swapping
the file under a live connection pool is not safe — so it returns an actionable error
instead; the next session heals the store. `RECARTO_AUTO_REPAIR=0` disables every
automatic repair (`recarto repair` still works) if you would rather inspect a damaged
store before anything rewrites it.

## Cross-repo workspace memory (RECARTO_WORKSPACE)

Recarto's store is per-repo, but some knowledge spans repos: your preferences, org-wide
decisions, conventions shared by a polyrepo project. Set a workspace name to open a
second, cross-repo store alongside every repo store:

```sh
export RECARTO_WORKSPACE=acme
```

With it set:

- `record_memory` accepts `scope: "workspace"` to store a memory there (default stays
  `repo`); workspace memories are branch-less by construction.
- `recall_memory`, `search_bugs` and `list_memory` search both stores and label
  workspace hits with `scope: "workspace"`; `get_memory`/`forget_memory`/`complete_todo`
  resolve ids across both.
- Session start injects a budgeted "Workspace memory" tier next to the repo tier.
- The workspace store works from **any** directory — including one that is no git repo
  at all — because it is keyed by the name, never by the working directory.
- With HTTP sync configured (§ below), the workspace store syncs under its own
  name-derived bucket key automatically: every machine (or ephemeral sandbox) sharing
  the same `RECARTO_WORKSPACE`, server and key converges.

Without `RECARTO_WORKSPACE`, `record_memory` has no `scope` parameter.

Workspace memories surface at session start and via recall — never through the
file-anchored just-in-time read/edit hooks, whose repo-relative paths are ambiguous
across repos.

## Serving multiple repos from one session (RECARTO_REPOS)

A session is normally cd'd into the one repo it works on, and Recarto resolves that
repo from the working directory. Some sessions aren't: a multi-repo verifier or test
runner working from a scratch directory with several checkouts beside it. List those
checkouts explicitly and one Recarto process serves them all:

```sh
export RECARTO_REPOS=/work/task/repo1:/work/task/repo2   # filepath list; ';' on Windows
```

Each listed root resolves to the SAME per-repo store a session cd'd into it would
use (the store key is the git common dir, not the serving process's cwd), so the
repo-less session reads and writes exactly the memories the cd'd sessions see:

- Graph and file tools (`search_graph`, `get_code_snippet`, `get_file_outline`, …)
  take an optional `repo` (name or path) to target a served repo; omitted = the cwd
  repo (from a folder without code, see below), and an unknown name errors with the
  served list. Tools offer `repo` only while at least one listed repo besides the
  cwd repo is served.
- `recall_memory`/`search_bugs`/`list_memory` merge every served repo's memories
  (hits labeled `repo`); `record_memory`/`record_bug` take `repo` to write into a
  specific repo's store (from a folder without code, see below); id lookups resolve
  across all of them.
- The read/edit hooks map each touched file to the repo that owns it, so a memory
  anchored to `a/b/c.go` in repo1 fires even when the session reads it as
  `/work/task/repo1/a/b/c.go` from outside that repo — and edits reindex the owning
  repo's graph.
- With HTTP sync configured, every served repo's store syncs under its own
  root-commit key, exactly as if a session were cd'd there.

Missing paths, non-git directories and duplicates are skipped silently — an
incomplete list never fails the session. Pair with `RECARTO_WORKSPACE` (§ above)
for the cross-repo store that belongs to no single repo.

### Memory writes from a folder without code

When `recarto serve` starts in a folder outside git that holds no file Recarto indexes, and `RECARTO_REPOS` serves at least one repo, `record_memory` and `record_bug` called without `repo` store into a served repo, not the folder's own store.

- The server decides this once, when it starts, and looks for such a file for at most 2 seconds, as session start does. A folder it has not finished checking by then counts as holding code. Files added to or removed from the folder later change nothing until the next start.
- A file anchor names the real files at that path in the served repos. An absolute path is taken as given; a relative one is tried under each repo's root, never under the folder. Symlinks are followed, and a file belongs to the innermost served repo that contains it. The memory is anchored to the file's path relative to that repo.
- **One repo:** the memory goes to it. Each file anchor must name a file in it. With `supersedes_id`, its store must hold the memory it replaces; otherwise nothing is stored.
- **Several repos:** the anchors choose the repo.
  - A file anchor is in the repos where it names a file.
  - A symbol anchor is in the repos whose index has a symbol by exactly that name, case included: bare, qualified, or the `Type.Method` end of a qualified name. A repo whose first index has not finished may hold any name: it can keep another repo from being chosen, but a symbol never chooses it. A repo being refreshed is judged by its index as it stands. A repo with no indexable files holds no names.
  - `supersedes_id` adds the repos whose stores hold that memory, so a replacement is stored beside the memory it replaces.
  - The memory goes to the one repo in every anchor's set. Each file anchor must name one file there.
- Otherwise nothing is stored. The reply says which anchors did not settle it and which values to pass as `repo`, and for `record_memory` with a workspace, `scope: "workspace"`.
- A stored reply names the repo (`repo`) and the memory it replaced (`superseded_id`).
- Replies, errors and labels leave the folder out of the served repos and name each repo by the value that reaches it as `repo`: its name, or its worktree path when another served repo or the folder has the same name.

With no repo served, writes go to the folder's own store. An explicit `repo` and `scope: "workspace"` work as before.

### Graph and file tools from a folder without code

When `recarto serve` starts outside git in a folder with no file Recarto indexes,
the decision is fixed for that server. With no repo served, graph tools say no code
is indexed and `search_content` searches the folder.

- **One served repo:** graph tools answer exactly as they do with `repo` naming it,
  with every argument passed on as given.
- **Several served repos:** each call first refreshes every repo with code, side by
  side, within one wait of about 3 seconds. A repo with no indexable files is not
  waited for and gives no graph results, but can still contribute text matches.
  - `search_graph`, `query_graph` without `path`, `find_implementations`,
    `find_annotated`, `get_architecture` and `get_graph_delta` cover every repo,
    label entries, and share result limits. A hint names `repo` to narrow a
    capped result; architecture and delta replies have one section per repo.
  - `search_graph` lists exact names and qualified matches first, including
    test definitions and receiver-qualified names such as `Pool.Drain`.
    Within each group, repos take turns in `RECARTO_REPOS` order. The shared
    limit applies after this merge.
  - `get_task_context` ranks explicit matches first across the served repos and
    labels each result. Pass `repo` for just one repository and the optional
    shared workspace. `analyze_impact` asks for a repository when the symbol
    has multiple owners.
  - `find_references`, `trace_call_path` and `get_code_snippet` answer from the one
    repo with the symbol, or list the repos to pick if several have it. If none
    do, `find_references` returns text hits from every repo, `trace_call_path`
    gathers suggestions from every repo, and `get_code_snippet` reports not found.
  - `get_file_outline`'s `file`, `get_code_snippet`'s `file` and `query_graph`'s
    `path` follow the ownership rule above. One real file routes the call to its
    repo. Several: `get_file_outline` lists them with repo and relative path,
    `get_code_snippet` answers from the one holding the symbol or lists those that
    do, and `query_graph` returns each file's nodes, labelled. None: the reply says
    no served repo has the file.
- `search_content`, with one served repo or several, lists the folder's matches
  first, then each repo's, every match labelled with its repo or the folder.
  `offset` and `limit` page that joined list. With `language`, the folder is not
  searched. A part that cannot be read or listed is left out and named in the reply.
- An unfinished or refreshing repo is reported once, through the answering repo's
  own hint or in `notes`.

### Session start in a folder without code

When a conversation starts in a folder outside git that holds no file Recarto indexes, and `RECARTO_REPOS` serves at least one repo, its session-start block shows the served repos:

- The choice is made at the conversation's first session start and kept, with the repos then served in their order, for the whole conversation. A new conversation decides again.
- **One repo:** the block a session started in that repo shows, plus the line naming it.
- **Several repos:** a line per repo with its name and file and symbol counts, or its still-being-indexed or not-built-yet line; then each repo's code map, recent bugs, recent changes and memories, labelled with the repo.
  - Each repo's and the workspace's top pinned do-not-repeat, and the per-repo lines, always show.
  - The workspace takes at most a third of `RECARTO_SESSION_BUDGET`. The rest, including what the workspace leaves unused, is split equally between the repos. What all repos leave unused goes into one pool, which is offered once to each repo in turn, starting with the first; a repo can use it for items its own share could not hold. Tokens no repo can use stay unused. The block's header and closing lines use what is left.
  - A memory held by several served stores shows once.
- **`resume`** shows only memories the conversation has not been shown, labelled with their repo, and never waits.
- **Names:** a repo is named by its name, or by its worktree path when another served repo or the folder has the same name. That value works as `repo`, and the block lists these values. When two served repos' paths differ only in letter case, the later one has no such value, and its label says the repo argument cannot select it.
- A repo `RECARTO_REPOS` no longer serves still shows in that conversation, named by its path and marked as no longer served; it is not indexed. A checkout that cannot be opened is left out; when none can be, the block says so and shows the workspace tier.
- The conversation counts as a session in each of its repos, so their recent changes, in the block, in a session started in the repo and in `get_graph_delta`, include changes made from the folder.
- The folder's own memories are not shown; `recall_memory` and `list_memory` still find them. The folder is not indexed while it holds no code.

### Stop in a folder without code

In a conversation started in such a folder, a Stop ends the conversation's session in the folder's store and in each of its repos. It waits at most 0.5 s in total for stores other processes are writing to, for example during an index, and a busy store does not hold up the end of a free one. The memory sync push is outside that limit and keeps its own 5-second limit per store.

An end that does not fit is left pending with the Stop's time, and whoever writes it later writes that time:
- **The folder's end:** a background `recarto warm` the Stop starts (it stops after 30 minutes), the conversation's next Stop, or the next session start in the folder.
- **A repo's end:** the same, also for a repo the folder no longer serves, or any later session start that serves the repository, in any of its worktrees or in another folder that serves it.

A pending end is recorded before its time is taken, so journal pruning in the repo never drops the changes it makes reachable. Until a repo's end is written, recent changes in that worktree count the conversation as still open and its journal is not pruned; nothing outside that repository is affected.

**When a folder or checkout disappears:** the next session start in any repo or folder drops the pending end of a folder that no longer exists. A repo's pending end stays with its repository: if the conversation's checkout is deleted, or its path now holds another repository, the next session start that serves the original repository writes it. It is never written into another repository.

**When the pending records cannot be created**, for example on a filesystem without hard links or in a cache folder that cannot be written: the Stop still writes the end in every store that is free within the 0.5 s. The hook's error output names the failure and each store that stayed busy; the conversation's next Stop writes those ends with its own time.

A file in the cache's `pending-ends` folder that cannot be read is ignored, and removed once it is older than the background run's 30-minute limit. On Windows, a file there whose permissions forbid Recarto to read it stays until you delete it.

## Sharing active project memories in Git

`recarto snapshot export` writes all **active** project memories to
`.recarto/memory.jsonl`. Review the file before committing it. It can include
author, branch, code references and bug details. It omits local recall
activity and derived search indexes. The CLI writes a temporary file and
replaces the previous snapshot only after a successful write.

`recarto snapshot import` merges the file into the current store in one
transaction. With `team-snapshot` enabled, session start also tries to merge a
changed snapshot and skips unchanged content. Snapshot and sync imports
assume a trusted source and bypass the write-time secret filter. Disable
`team-snapshot` before working with untrusted snapshots. A snapshot directory
or file reached through a symlink is rejected.

## Sharing memory across machines (HTTP sync)

Recarto's store is per-machine: working the same repo from a laptop, a desktop, and an
ephemeral CI/agent sandbox gives each one its own independent memory. HTTP sync converges
just the **memory** (preferences, learnings, decisions, bugs, todos) across machines —
never the code graph, which is derived from source, per-worktree, and rebuilt locally in
seconds regardless of sync.

**Run a server** (one instance is enough — this is per-user data, not a multi-tenant
service):

```sh
RECARTO_SERVER_KEY=<a long random token> recarto server --addr :8080 --data-dir /var/lib/recarto-sync
```

Put it behind a TLS-terminating reverse proxy, or pass `--tls-cert`/`--tls-key` directly.
`RECARTO_SERVER_KEY` is required — the process refuses to start without it.

**Point every machine's client at it**, using the same static key:

```sh
export RECARTO_SYNC_URL=https://recarto-sync.internal
export RECARTO_SYNC_KEY=<the same token>
```

That's it — with both set, sync is fully automatic:

- **Session start**: a bounded pull merges remote changes in before recall runs, so
  injected context reflects other machines' work.
- **Session stop**: a bounded push sends anything recorded this session — the reason an
  ephemeral sandbox that's about to be destroyed still contributes what it learned.
- **`recarto serve` (MCP)**: also syncs on a `RECARTO_SYNC_INTERVAL`-second timer
  (default 60s) for long-lived sessions.
- `recarto sync [--pull] [--push] [--full]` runs it manually; `recarto status` and
  `recarto doctor` show sync state (repo key, cursor, pending pushes, reachability).

Sync is entirely optional and additive: with no `RECARTO_SYNC_URL`/`RECARTO_SYNC_KEY`,
behavior is identical to today, and every sync attempt is best-effort and time-boxed — an
unreachable or slow server is never allowed to block or fail a local operation. **Full
offline mode keeps working exactly as before**; sync just catches up whenever the server
is next reachable.

Machines are matched up by the repo's first (root) commit, not by local path — so a
laptop clone and a fresh ephemeral sandbox clone of the same repo converge automatically.
For a shallow clone (no reachable root commit) or to intentionally group otherwise-
unrelated repos onto one sync key, set `RECARTO_SYNC_REPO` explicitly on every machine
that should share it.

Under the hood: writes merge via the same MinHash near-duplicate detection Recarto
already uses locally (an update wins on last-write-wins by timestamp; independently
authored near-duplicate memories converge into one, reinforced), so two machines editing
concurrently — including while offline — reconcile without conflicts to resolve by hand.
An explicit `forget` propagates as a tombstone; routine local housekeeping (archiving,
dedup, GC) never does, so one machine's cleanup can't delete another's memories.

### Deploy the sync server with Docker Compose

The repo ships a `Dockerfile` and `docker-compose.yml` that run `recarto server` as a
single long-lived container, plain HTTP internally, fronted by your own TLS-terminating
reverse proxy.

```sh
cp .env.example .env
# edit .env: set RECARTO_SERVER_KEY, e.g.  openssl rand -hex 32

docker network create proxy   # once, unless your proxy already has a network to join

docker compose up -d --build
```

Then point every client machine at the proxied URL, same as any other server (§ above):

```sh
export RECARTO_SYNC_URL=https://recarto-sync.example.com
export RECARTO_SYNC_KEY=<the same token as RECARTO_SERVER_KEY>
```

By default the container joins an **external** `proxy` Docker network and publishes no
host port — only a reverse proxy on that network can reach it. If you front it with a
proxy running on the host instead (not dockerized), comment out `networks:` in
`docker-compose.yml` and uncomment the `ports: ["127.0.0.1:8080:8080"]` line so it's only
reachable from localhost.

Whichever proxy you use, it must:
1. **Terminate TLS** — the bearer token travels in the `Authorization` header and must
   never cross an unencrypted public hop.
2. **Forward the request path unmodified** (`/v1/repos/{key}/changes`, `/v1/issues`, `/v1/import`, `/mcp`, `/healthz`).
3. **Allow request bodies up to 32 MB** (`client_max_body_size 32m;` in nginx) and not
   strip `Content-Encoding: gzip`.

Example nginx config:

```nginx
server {
  listen 443 ssl;
  server_name recarto-sync.example.com;
  # ssl_certificate ...; ssl_certificate_key ...;
  client_max_body_size 32m;
  location / {
    proxy_pass http://recarto-sync:8080;   # or 127.0.0.1:8080 for a host proxy
    proxy_set_header Host $host;
  }
}
```

Caddy is a one-liner (auto-TLS, body size and gzip pass through by default):

```
recarto-sync.example.com {
  reverse_proxy recarto-sync:8080
}
```

For Traefik, uncomment and adjust the `labels:` block already present in
`docker-compose.yml`.

**Known caveat:** the server's rate limiter keys on the TCP peer address and does not
read `X-Forwarded-For`, so behind a reverse proxy every client shares one rate-limit
bucket (20 req/s, burst 60). For a personal, few-machine sync setup this is comfortably
within headroom; it only matters if you're fronting a large fleet.

State lives entirely in the named `recarto-sync-data` volume — back it up like any other
SQLite data directory, and it survives `docker compose restart`/upgrades.

### Issue reports (one-way delivery)

- **Which reports leave the machine:** Only new `report_recarto_issue` calls (`error`,
  `quality`, `friction`, `gap`) made while both `issue-reports` and `sync` are enabled and
  `RECARTO_SYNC_URL`/`RECARTO_SYNC_KEY` are set. Each call is still saved locally, filtered
  for secrets before writing, and should not include proprietary source code. Delivery works
  from non-git scratch directories and multi-repo sessions, counting once per call. Older
  local reports, prior local counts, and prior source repos are never backfilled. Local
  `recarto feedback` commands stay local and never pull central reports or resolutions back;
  manual archives (`recarto export`/`recarto import`) and ordinary per-repo memory sync
  (including project bugs and memory ratings) stay separate.
- **How to recognize unconfirmed delivery:** `report_recarto_issue` waits up to
  `RECARTO_SYNC_TIMEOUT` (default 5s) and returns `"delivery": "delivered"` only after the
  sync server saves the occurrence (`"delivery": "local"` when sync is off or unconfigured).
  On failure, server rejection, or timeout, the report is still saved locally and the tool
  returns `"delivery": "unconfirmed"` with a `"warning"` stating that server delivery was
  not confirmed and whether it will retry.
- **Limits of retry when a VM is discarded:** Unconfirmed occurrences from transient
  failures or timeouts stay queued in the local feedback store and retry automatically on
  subsequent sync opportunities (later `report_recarto_issue` calls, `recarto serve`
  periodic sync, SessionStart/Stop hooks, and `recarto sync` / `recarto sync --push`) only
  while that local store survives and the same `RECARTO_SYNC_URL` remains configured.
  Permanent per-payload rejections (`400`, `413`, `422`) are dropped from the retry queue so
  they do not block later reports. Retries of already-accepted occurrences are idempotent.
  If a disposable VM is discarded before an unconfirmed delivery reaches the server, its
  local queue is lost with the VM and that report cannot be retried.

### Remote issue triage over MCP (for Kanship)

`recarto server` exposes the central issue inbox over a stateless Streamable HTTP MCP endpoint at `/mcp`. A maintainer can triage reports collected from all projects in a fresh session without the original reporting VM or a local MCP launcher.

#### Server setup

Set `RECARTO_SERVER_TRIAGE_KEY` to a random token distinct from `RECARTO_SERVER_KEY`:

```sh
# Standalone CLI
export RECARTO_SERVER_KEY=<sync-token>
export RECARTO_SERVER_TRIAGE_KEY=<distinct-maintainer-token>
recarto server --addr 127.0.0.1:8080 --data-dir /var/lib/recarto-server
```

For Docker Compose, uncomment `RECARTO_SERVER_TRIAGE_KEY` in `.env` and restart with `docker compose up -d`.

When `RECARTO_SERVER_TRIAGE_KEY` is unset, blank, or equal to `RECARTO_SERVER_KEY`, `/mcp` stays unavailable (`503 Service Unavailable`) while ordinary memory sync and `POST /v1/issues` continue normally.

#### Adding the remote MCP server to Kanship

Register the sync server's remote MCP URL in Kanship's Recarto project settings:

- **Transport:** Streamable HTTP (remote MCP URL)
- **URL:** `https://<sync-server-host>/mcp`
- **Header:** `Authorization: Bearer <RECARTO_SERVER_TRIAGE_KEY>`

Keep `RECARTO_SERVER_TRIAGE_KEY` only in the Recarto project configuration. Never reuse `RECARTO_SYNC_KEY` / `RECARTO_SERVER_KEY`: ordinary sync credentials receive `401 Unauthorized` on `/mcp`, and `RECARTO_SERVER_TRIAGE_KEY` receives `401 Unauthorized` on `/v1/*` sync and issue-submission endpoints.

#### Triage operations

- **`list_recarto_issues`**: Lists central issue reports across all projects and report types, ranked by occurrence count descending then most recent (`updated_at` descending).
  - Arguments: `status` (`"open"` default, `"fixed"`, or `"all"`), `limit` (default `50`, max `200`), `offset` (default `0`).
  - Returns compact summaries (`id`, `title`, `status`, `type`, optional `severity`, `count`) plus `count`, `total`, `has_more`, and `next_offset` so every match is reachable. An empty result returns `issues: []` with `total: 0` (not an error); invalid inputs or server/store failures return an MCP tool error (`isError: true`).
- **`get_recarto_issue`**: Looks up an open or fixed report by `id`.
  - Returns `found: true` with `issue` (`id`, `title`, `status`, `type`, `severity`, `count`, `detail`, `tool`, `repro`, `suggested_fix`, `recarto_version`, `source_repos`, `fix_ref`, `created_at`, `updated_at`), or `found: false` for unknown IDs.
- **`resolve_recarto_issue`**: Marks an open report fixed centrally by `id`, optionally storing `fix_ref` (for example, a Git commit hash or PR link).
  - Returns `outcome`: `"resolved"` (persists across server restarts, removes the report from the default open list, and remains visible by ID and in `status: "fixed"` / `"all"`), `"already_fixed"` (preserves any existing `fix_ref` without overwriting), or `"not_found"`.
  - A fresh recurrence of the same problem with a new occurrence ID opens a separate new report and leaves the fixed report untouched.

### Seed the server from an existing local history

Ordinary sync sends queued local changes and deletions. Use `recarto export`
to seed a new server with a complete collection, including history that has
already left the outbox. The archive covers every per-repo store in the
cache, including archived, done and superseded records, plus the global
feedback store under its own key. It omits code graphs.

The exporter finishes the archive before replacing an existing file.
Import validates the complete archive before applying it in batches. A
storage failure can leave earlier batches committed. Retry the same archive
after resolving the error.

Export and upload in one step:

```sh
recarto export --push   # writes recarto-export-<date>.ndjson.gz, then uploads it
```

Or split across two steps (e.g. write the archive on a laptop, upload from elsewhere):

```sh
recarto export --out history.ndjson.gz
recarto import history.ndjson.gz
```

`--push`/`import` reuse `RECARTO_SYNC_URL`/`RECARTO_SYNC_KEY` (or `--url`/`--key`), so no
extra server-side configuration is needed: the same `POST /v1/import` endpoint authenticates
with the existing `RECARTO_SERVER_KEY` and merges every entry through the identical
MinHash/LWW/tombstone core an ordinary push uses — so a memory that already converged
elsewhere reinforces rather than duplicates, and an import is safely re-runnable. Because
each accepted entry bumps the target repo's sync cursor exactly like a push, **no other
client needs any change to benefit**: every machine's next ordinary session-start pull
picks up the seeded history automatically.

Each project's server key is derived the same way an ordinary client push derives it (the
repo's root commit, not its local path — see above), computed offline from each store's
recorded metadata. A store with no resolvable root commit (a shallow clone) is skipped and
named in the summary. A whole-machine export can't apply `RECARTO_SYNC_REPO` to fix this —
one override would collide every unrelated project it enumerates into the same bucket — so
export that project on its own instead, from inside its checkout, exactly like ordinary sync
requires:

```sh
cd path/to/that/shallow/clone
RECARTO_SYNC_REPO=<key> recarto export --repo --push
```

## Development

```sh
make test     # go test ./...
make vet      # go vet ./...
make fmt      # gofmt -l .
```

CI runs the suite on Linux, macOS and Windows, gofmt-checks every file, and
cross-compiles all three release targets with `zig cc`.

## Contributing

Issues and pull requests are welcome on [GitHub](https://github.com/gerwim/recarto),
and contributions are accepted under the MIT licence. GitHub is a mirror of the main
repository: accepted changes are applied there and reach GitHub through the mirror.
See [CONTRIBUTING.md](CONTRIBUTING.md).

## Security

Report vulnerabilities privately, as described in [SECURITY.md](SECURITY.md).

## Licence

Recarto is released under the [MIT licence](LICENSE). The binary also contains
third-party code and the potion-base-8M and all-MiniLM-L6-v2 models, each under
its own licence. Run `recarto licenses` to read the notices.
