// Package agents holds Recarto's agent-neutral lifecycle-hook engine. Host
// adapters (claudecode, opencode, copilot, agy) translate each tool's payloads to and
// from the neutral Event/Result types; Handle runs the shared logic in between,
// and the per-host installers register the MCP server, hooks, and instructions.
package agents

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
)

// EventKind enumerates the lifecycle events Recarto reacts to.
type EventKind int

const (
	KindSessionStart EventKind = iota
	KindPostRead
	KindPostEdit
	KindAugment
	KindStop
	KindShell
	KindTaskContext
)

// FileStamp records a file's size and mtime captured at read time for hosts
// whose PostRead runs after a deferred interval (agy). When Known is false
// (claude, opencode, copilot), readBefore stats the file at handle time. When
// Known is true and Valid is false, stat failed at read time and repeat-read
// tracking stays silent rather than attributing the read to a later file.
type FileStamp struct {
	Known   bool
	Valid   bool
	Size    int64
	ModTime int64 // UnixNano
}

// Event is the agent-neutral hook input. Adapters populate the fields relevant to
// the Kind; unused fields stay zero.
type Event struct {
	Kind      EventKind
	Agent     string // sessions.agent: "claude-code" | "opencode" | "copilot" | "agy"
	SessionID string
	// AgentID names the conversation within the session the hook fired in when
	// the host runs several under one session id (a Claude Code subagent's
	// agent_id); "" for the session's main conversation.
	AgentID  string
	Source   string
	FilePath string // absolute path (PostRead/PostEdit)
	Pattern  string // grep/glob query (Augment)
	Prompt   string // user input, used in memory only (TaskContext)
	// Path is the path a Grep/Glob call searches, as the tool got it; "" when
	// the call names none (Augment).
	Path       string
	ToolResult string // raw tool result text (PostRead token estimate)
	StopActive bool
	Command    string // shell command line (Shell)
	CWD        string // the directory a relative Path or shell path resolves against (Augment, Shell)
	// Trigger is the ShellCommands key a per-command host hook was started for
	// ("" when the host starts one hook for every shell call). Only the hook of
	// the line's first such command acts, so a line matching several starts
	// one hint, not one per match.
	Trigger string
	// Patterns and Files are Command as RunHook read it: the searches it runs
	// and the absolute paths of the files it prints (Shell).
	Patterns []string
	Files    []string
	// SearchPaths are where the searches lead: the absolute paths RunHook read
	// from Path (Augment) or Command (Shell), with their symlinks resolved
	// (realPath). nil when a search names none, or one RunHook cannot resolve:
	// the hint then covers every served repo.
	SearchPaths []string
	// ReadRanged reports that the agent asked a read for a line range.
	// ReadFirst..ReadLast are the 1-based lines the read returned; both are 0
	// when the host did not say (PostRead).
	ReadRanged          bool
	ReadFirst, ReadLast int

	// WorkDir overrides the process working directory when opening the App and
	// starting background warm runs, for hosts (Antigravity CLI) that launch
	// hooks from their config directory instead of the user's workspace.
	// "" keeps os.Getwd() (claude, opencode, copilot).
	WorkDir string

	// ReadTotalLines, when > 0, is the file's total line count reported by the
	// read output header (e.g. agy's "Showing lines X-Y of Z"), used for
	// whole-file coverage instead of reading the file's later line count on disk.
	ReadTotalLines int

	// ReadFileStamp pins the file version captured when a deferred read ran.
	ReadFileStamp FileStamp
}

// Result is the agent-neutral hook output. Context is injected as the host's
// "additional context"; SystemMessage is shown to the human. Block asks the
// host to refuse this Stop once and feed Reason back to the model as an
// instruction — the only Stop channel an LLM acts on. Adapters without a block
// channel ignore Block/Reason.
type Result struct {
	Context       string
	SystemMessage string
	Block         bool
	Reason        string
	// Failure is a failure that leaves the result usable: RunHook delivers the
	// result, then reports the failure on the hook's error channel.
	Failure error
}

// Adapter converts a host's hook payloads to and from the neutral types.
type Adapter interface {
	Decode(kind EventKind, in io.Reader) (Event, error)
	Encode(kind EventKind, out io.Writer, res Result) error
}

// KindFromString maps a CLI event token to an EventKind.
func KindFromString(s string) (EventKind, error) {
	switch s {
	case "session-start":
		return KindSessionStart, nil
	case "post-read":
		return KindPostRead, nil
	case "post-edit":
		return KindPostEdit, nil
	case "augment":
		return KindAugment, nil
	case "stop":
		return KindStop, nil
	case "task-context":
		return KindTaskContext, nil
	case "shell":
		return KindShell, nil
	}
	return 0, fmt.Errorf("unknown event %q (session-start|post-read|post-edit|augment|stop|shell)", s)
}

// RunHook decodes the event with ad, runs the shared Handle against the App
// open returns, then encodes the result back through ad. It reads a shell
// command line and resolves a Grep/Glob call's path first. Hooks fail open: an
// open or Handle error returns before any output — even advisory context built
// before a failing side effect is dropped — for the (non-blocking) caller to
// log. open is called only for an event with something to act on: an idle one,
// or one whose features are all off, encodes the empty result without
// resolving git or opening a store. open may itself find the event idle (a nil
// App, e.g. a post-edit outside every served repo).
func RunHook(ctx context.Context, open func(Event) (*app.App, error), ad Adapter, kind EventKind, in io.Reader, out io.Writer) error {
	ev, err := ad.Decode(kind, in)
	if err != nil {
		return err
	}
	if ev.Kind == KindShell {
		if p := parseShell(ev.Command, ev.CWD); ev.Trigger == "" || ev.Trigger == p.owner {
			ev.Patterns, ev.Files, ev.SearchPaths = p.patterns, p.files, p.paths
		}
	}
	if ev.Kind == KindAugment && ev.Path != "" {
		if p := searchPath(ev.Path, ev.CWD); p != "" {
			ev.SearchPaths = []string{p}
		}
	}
	if idle(ev) || !Wanted(ev.Kind, features.Load()) {
		return ad.Encode(kind, out, Result{})
	}
	a, err := open(ev)
	if err != nil {
		return err
	}
	if a == nil {
		return ad.Encode(kind, out, Result{})
	}
	res, err := Handle(ctx, a, ev)
	if err != nil {
		return err
	}
	return errors.Join(ad.Encode(kind, out, res), res.Failure)
}

// Opened adapts an already-open App to RunHook's opener.
func Opened(a *app.App) func(Event) (*app.App, error) {
	return func(Event) (*app.App, error) { return a, nil }
}

// Wanted reports whether f leaves on a feature of kind's hook. Handle checks
// each feature itself; this only spares a hook with none on from opening a store.
func Wanted(kind EventKind, f features.Set) bool {
	switch kind {
	case KindTaskContext:
		return f.On(features.TaskContext) && f.On(features.GraphTools)
	case KindPostRead:
		return f.On(features.RepeatedReads) || f.On(features.LargeReads) ||
			f.On(features.BugWarnings) || f.On(features.Guidance) || f.On(features.Todos)
	case KindAugment:
		return f.On(features.SearchHints)
	case KindShell:
		return f.On(features.ShellHints)
	}
	return true
}

// idle reports whether ev has nothing to act on, judged from the payload alone.
// It mirrors the handlers' own early returns, so skipping Handle for it changes
// neither output nor ledger. A Grep/Glob pattern that names no identifier
// (a stemless glob like "*.cs", a path, regex syntax alone) is idle too: it
// gets no hint and never touches the ledger. A shell line is idle unless it searches or prints a
// file: builds, tests, git and writes never reach the store.
func idle(ev Event) bool {
	switch ev.Kind {
	case KindTaskContext:
		return !HasTaskClues(ev.Prompt)
	case KindPostRead:
		return ev.FilePath == ""
	case KindPostEdit:
		return !filepath.IsAbs(ev.FilePath) // owningRepo rejects relative paths
	case KindAugment:
		return len(searchIdentifiers(ev.Pattern)) == 0
	case KindStop:
		return ev.SessionID == ""
	case KindShell:
		return len(ev.Patterns) == 0 && len(ev.Files) == 0
	}
	return false
}
