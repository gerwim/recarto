package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/version"
)

// Catalogue controls which tools a single stdio session offers. A smaller
// catalogue cannot turn on a feature that the user disabled.
type Catalogue uint8

const (
	AllTools Catalogue = iota
	CoreTools
	TaskOnly
)

// NewServer builds the Recarto MCP server with every tool a's features leave on
// registered against a.
func NewServer(a *app.App) *sdk.Server {
	return AllTools.newServer(a.Served(), func(context.Context) (*app.App, error) { return a, nil })
}

// newServer builds the server sv describes; each tool call runs against the App
// get returns. This is the ONLY file that imports the MCP SDK: tool
// logic lives in SDK-free handlers (handlers.go), so an SDK upgrade or breaking
// change touches this file alone (the same isolation principle as the swappable
// Lexical backend).
func (tools Catalogue) newServer(sv app.Served, get func(context.Context) (*app.App, error)) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "recarto", Version: version.Version}, &sdk.ServerOptions{Instructions: tools.serverInstructions(sv.Features)})
	if tools == TaskOnly {
		if sv.Features.On(features.GraphTools) {
			tools.addTask(s, sv, get)
		}
		return s
	}
	sessionID := "mcp:" + ids.New()
	f := sv.Features
	if f.On(features.MemoryTools) {
		// Without a workspace, record_memory has no scope and recall finds no
		// workspace memories, so neither description mentions the store.
		recordDesc := "Save durable knowledge or reinforce a near-duplicate. Review conflict_candidates before replacing via supersedes_id."
		recallDesc := "Rank related memories across stores. Check details with get_memory."
		if sv.Workspace {
			recordDesc += recordWorkspace
			recallDesc += recallWorkspace
		}
		addToolSchema(s, get, "record_memory", recordDesc, recordMemorySchema(sv), tools.recordMemory)
		addTool(s, sv, get, "record_bug",
			"Save an error, cause and fix. Include the affected file or symbols.",
			recordBug)
		addTool(s, sv, get, "recall_memory", recallDesc, tools.recallMemory)
		addTool(s, sv, get, "get_memory",
			"Fetch details missing from a memory excerpt.",
			getMemory)
		if tools == AllTools {
			addTool(s, sv, get, "search_bugs",
				"Find past fixes by symptom.",
				searchBugs)
			addTool(s, sv, get, "list_memory",
				"Browse previews, newest first. Page by offset + count. Use get_memory for full text.",
				listMemory)
			if f.On(features.Todos) {
				addTool(s, sv, get, "complete_todo",
					"Close an active todo so it stops resurfacing.",
					completeTodo)
			}
			addTool(s, sv, get, "forget_memory",
				"Permanently remove an erroneous memory. To replace it, record with supersedes_id.",
				forgetMemory)
			addToolSchema(s, get, "rate_memory",
				"Verify or dispute memories. Optionally replace disputed entries.",
				rateMemorySchema(sv),
				func(ctx context.Context, a *app.App, in RateMemoryInput) (RateMemoryOutput, error) {
					return rateMemory(ctx, a, sessionID, in)
				})
		}
	}
	if f.On(features.GraphTools) {
		tools.addTask(s, sv, get)
		addTool(s, sv, get, "search_graph",
			"Rank definitions by name or question. When searching by concept, candidate_symbols can boost likely names. For text use search_content."+omittedName,
			searchGraph)
		addTool(s, sv, get, "search_content",
			"Search the whole worktree respecting .gitignore, including files the graph doesn't index. total ignores caps. If truncated, page by offset + count. If per_file_capped, raise max_per_file.",
			searchContent)
		addTool(s, sv, get, "get_code_snippet",
			"Read a body or batch (2000 tokens). Continue with cursor=next_cursor. Retry skipped symbols singly. For ambiguous candidates use ref as symbol. Refresh stale refs with search_graph.",
			getCodeSnippet)
		if tools == AllTools {
			addTool(s, sv, get, "analyze_impact",
				"Find likely affected callers, uses and tests. Static evidence with path confidence. Default 800 tokens.",
				AnalyzeImpact)
			addToolSchema(s, get, "trace_call_path",
				"Chains read in calls direction in both modes. Low-confidence hops are candidates to verify. Empty chains mean unknown symbol, root-only means no edges. For types use find_implementations or find_references.",
				traceCallPathSchema(sv), traceCallPath)
			addTool(s, sv, get, "get_architecture",
				"Top modules and dependencies. Check totals and truncated. Narrow with scope.",
				getArchitecture)
			addToolSchema(s, get, "query_graph",
				"Combine node and edge filters with AND. At least one filter is required. For ranked results use search_graph."+omittedName,
				queryGraphSchema(sv), queryGraph)
			addTool(s, sv, get, "get_file_outline",
				"File symbols, parents, signatures and line ranges in source order. Page by offset + count."+omittedName,
				getFileOutline)
			addTool(s, sv, get, "find_implementations",
				"Direct subtypes and supertypes. match=name means the base is unresolved. Go methods match T, pointer_methods require *T. Use ref to select a definition."+omittedName,
				findImplementations)
			addTool(s, sv, get, "find_annotated",
				"Find declarations by attribute or decorator. search_graph can't match those names and grep includes comments."+omittedName,
				findAnnotated)
			addTool(s, sv, get, "find_references",
				"Find graph uses plus a word-boundary text sweep. Check truncated and match (resolved, name or text-only). resolved=false means no known definition. Prefer Type.Method.",
				findReferences)
			addTool(s, sv, get, "get_graph_delta",
				"Symbols changed since the last session here that changed it. A renamed file can show removals at the old path.",
				getGraphDelta)
		}
	}
	if tools == AllTools && f.On(features.IssueReports) {
		addToolSchema(s, get, "report_recarto_issue",
			"Report issues with Recarto itself to the maintainer's cross-repo queue. Include a minimal repro without proprietary source.",
			reportRecartoIssueSchema(sv), reportRecartoIssue)
	}
	return s
}

func (tools Catalogue) addTask(s *sdk.Server, sv app.Served, get func(context.Context) (*app.App, error)) {
	desc := "Start here for repo questions: find code, settings, literals, tests, changes and links"
	if sv.Features.On(features.MemoryTools) {
		desc += ", plus related memories and fixes"
	}
	addTool(s, sv, get, "get_task_context", desc+". Pass evidence=auto_v1 (550 tokens).", tools.getTaskContext)
}

// Keep the canonical-identifier explanation identical across list tools.
const omittedName = " Missing name means the last segment of qualified_name."

const (
	recordWorkspace = " Use scope=workspace for the shared workspace store."
	recallWorkspace = " Includes the workspace store (scope=workspace)."
)

// addTool adapts an SDK-free handler func(ctx, *app.App, In) (Out, error) into the
// SDK's typed tool handler, with the input schema sv calls for. Confining the
// SDK signature to this one adapter keeps every handler transport-agnostic and
// unit-testable.
func addTool[In, Out any](s *sdk.Server, sv app.Served, get func(context.Context) (*app.App, error),
	name, desc string, fn func(context.Context, *app.App, In) (Out, error)) {
	addToolSchema(s, get, name, desc, inputSchema[In](sv), fn)
}

// addToolSchema is addTool with an explicit InputSchema, used where a field needs
// a JSON-Schema enum (the jsonschema struct tag is description-only and cannot
// express enum).
func addToolSchema[In, Out any](s *sdk.Server, get func(context.Context) (*app.App, error),
	name, desc string, schema *jsonschema.Schema, fn func(context.Context, *app.App, In) (Out, error)) {
	sdk.AddTool(s, &sdk.Tool{Name: name, Description: desc, InputSchema: schema},
		func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
			a, err := get(ctx)
			if err != nil {
				var zero Out
				return nil, zero, err
			}
			out, err := fn(ctx, a, in)
			return nil, out, err
		})
}

// Serve runs the MCP server over stdio until the client disconnects. It is the
// body of `recarto serve`: the handshake is answered before any store opens.
func (tools Catalogue) Serve(ctx context.Context, cfg app.Config) error {
	sv, cfg, err := prepareServe(ctx, cfg)
	if err != nil {
		return err
	}
	return tools.serve(ctx, sv, func(ctx context.Context) (*app.App, error) { return app.OpenContext(ctx, cfg) },
		&sdk.StdioTransport{})
}

// prepareServe returns what a server offers and the config its open uses, with
// the code-less decision fixed now, before the handshake is answered: a file
// created after the server started never changes what tools without repo act on.
func prepareServe(ctx context.Context, cfg app.Config) (app.Served, app.Config, error) {
	sv, err := app.Describe(cfg)
	if err != nil {
		return app.Served{}, cfg, err
	}
	if cfg.DecideCodeless {
		codeless, err := app.CodelessNow(ctx, cfg)
		if err != nil {
			return app.Served{}, cfg, err
		}
		cfg.Codeless = &codeless
	}
	return sv, cfg, nil
}

// serve is Serve with the opener and transport injected, so tests can drive the
// full serve path — including the background open and sync goroutine — over an
// in-memory transport. It owns, and closes, the App open returns.
func (tools Catalogue) serve(ctx context.Context, sv app.Served, open func(context.Context) (*app.App, error), t sdk.Transport) error {
	mark := app.MarkServing
	switch tools {
	case TaskOnly:
		if !sv.Features.On(features.GraphTools) {
			return errors.New("serve --task-only requires graph-tools")
		}
		// A single-tool session cannot satisfy general hook suggestions.
		// Leave any full server's independent markers alone.
		mark = app.MarkTaskServing
	case CoreTools:
		if !sv.Features.On(features.GraphTools) && !sv.Features.On(features.MemoryTools) {
			return errors.New("serve --core requires graph-tools or memory-tools")
		}
		mark = app.MarkCoreServing
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Hooks point at the MCP tools only while a server marks their repo
	// (app.ServerRunning); marking before Run means every mark is held before
	// the handshake can be answered.
	for _, id := range sv.RepoIDs {
		release, err := mark(id)
		if err != nil {
			if tools == TaskOnly {
				continue // Only a performance hint.
			}
			// Unmarked, that repo's hooks only leave out their pointers at the tools; serving matters more.
			fmt.Fprintf(os.Stderr, "recarto: hooks will not point at the MCP tools: %v\n", err)
			continue
		}
		defer release()
	}
	o := startOpen(ctx, open)
	err := tools.newServer(sv, o.get).Run(ctx, t)
	// The cancel interrupts a running check, but an open in progress may be
	// repairing: leaving mid-repair risks the quarantine/install window, so wait.
	cancel()
	<-o.done
	if o.a != nil {
		err = errors.Join(err, o.a.Close())
	}
	return err
}

// openWait is how long a tool call waits for the store to open before failing;
// a variable so tests can change it.
var openWait = 10 * time.Second

var errStillOpening = errors.New("recarto is still opening its store: the integrity check or repair it runs at start-up can take minutes on a large store. Try again in a few minutes")

// opening is the background open of a serving process's App.
type opening struct {
	done chan struct{}
	a    *app.App
	err  error
}

// startOpen runs open in the background and, once it succeeds, the sync loop.
func startOpen(ctx context.Context, open func(context.Context) (*app.App, error)) *opening {
	o := &opening{done: make(chan struct{})}
	go func() {
		defer close(o.done)
		o.a, o.err = open(ctx)
		if o.err != nil {
			// Closing the session interrupts the open; that is not a failure to report.
			if ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "recarto: %v\n", o.err)
			}
			return
		}
		if o.a.HasSync() {
			go runSyncLoop(ctx, o.a)
		}
	}()
	return o
}

// get returns the opened App, waiting up to openWait for the open to finish.
func (o *opening) get(ctx context.Context) (*app.App, error) {
	select {
	case <-o.done:
	default:
		t := time.NewTimer(openWait)
		defer t.Stop()
		select {
		case <-o.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
			return nil, errStillOpening
		}
	}
	if o.err != nil {
		return nil, fmt.Errorf("recarto could not open its store: %w", o.err)
	}
	return o.a, nil
}

// runSyncLoop keeps a long-lived `recarto serve` session converged with the
// remote sync server for as long as the process runs: a periodic tick
// (RECARTO_SYNC_INTERVAL) catches up even an idle session, while
// a.SyncTrigger — signaled by write-tool handlers right after a successful
// record/complete/forget — collapses that wait to near-immediate for the
// common case of "I just wrote something, converge now". Every cycle is
// best-effort (Sync.Once already treats a network failure as non-fatal); this
// goroutine is detached from any single tool call, so a wedged or
// unreachable server can never block or fail one.
func runSyncLoop(ctx context.Context, a *app.App) {
	// Sync is best-effort by contract, but a panic in a goroutine takes down
	// the whole process — for a stdio MCP server that means dying before the
	// handshake and losing every tool, not just sync (the 1.2.0 SIGSEGV when
	// remote sync was configured from a non-git cwd). Contain any panic here:
	// background sync stops for the session, the server keeps serving.
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "recarto: background sync disabled after panic: %v\n", r)
		}
	}()
	// a.SyncInterval, not a.Sync.Interval: the primary repo's syncer is nil
	// when the cwd is not a git repo, while the workspace/RECARTO_REPOS
	// syncers this loop exists for are configured.
	ticker := time.NewTicker(a.SyncInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.SyncAll(ctx)
		case <-a.SyncTrigger:
			a.SyncAll(ctx)
		}
	}
}
