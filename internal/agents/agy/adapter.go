package agy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/features"
)

// Adapter translates Antigravity CLI (agy) hook payloads to and from
// agents.Event/Result and coordinates deferred PostToolUse -> PreInvocation
// hint delivery.
type Adapter struct {
	// PendingDir overrides <cache.Dir()>/agy-pending in tests.
	PendingDir string
	// Clock overrides clock.Real{} for stale-pending TTL tests.
	Clock clock.Clock

	// Per-invocation state captured during Decode for Encode.
	conversationID string
	stepIdx        int
}

type payload struct {
	LastUserInput  string   `json:"lastUserInput"`
	InvocationNum  int      `json:"invocationNum"`
	ConversationID string   `json:"conversationId"`
	CWD            string   `json:"cwd"`
	WorkspacePaths []string `json:"workspacePaths"`
	TranscriptPath string   `json:"transcriptPath"`
	StepIdx        int      `json:"stepIdx"`
	Error          string   `json:"error"`
	ToolCall       *struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"toolCall"`
	ExecutionNum       int    `json:"executionNum"`
	TerminationReason  string `json:"terminationReason"`
	ContinuationActive bool   `json:"continuationActive"`
}

type toolArgs struct {
	Path        string   `json:"Path"`
	StartLine   *float64 `json:"StartLine"`
	EndLine     *float64 `json:"EndLine"`
	ByteOffset  *float64 `json:"ByteOffset"`
	CommandLine string   `json:"CommandLine"`
}

func (a *Adapter) now() time.Time {
	if a.Clock != nil {
		return a.Clock.Now()
	}
	return clock.Real{}.Now()
}

func resolveWorkDir(cwd string, workspaces []string) string {
	if cwd != "" {
		return cwd
	}
	if len(workspaces) > 0 && workspaces[0] != "" {
		return workspaces[0]
	}
	return ""
}

func resolveToolPath(path, workDir string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	if workDir != "" {
		return filepath.Join(workDir, path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

func positiveFloat(v *float64) bool {
	return v != nil && *v > 0
}

func isNormalTermination(reason string) bool {
	return reason == "" || reason == "NO_TOOL_CALL"
}

func decodePayload(in io.Reader) (payload, error) {
	var p payload
	if err := json.NewDecoder(in).Decode(&p); err != nil && !errors.Is(err, io.EOF) {
		return payload{}, err
	}
	return p, nil
}

// Decode parses an agy hook payload into a neutral Event.
func (a *Adapter) Decode(kind agents.EventKind, in io.Reader) (agents.Event, error) {
	p, err := decodePayload(in)
	if err != nil {
		return agents.Event{}, err
	}
	a.conversationID = p.ConversationID
	a.stepIdx = p.StepIdx
	workDir := resolveWorkDir(p.CWD, p.WorkspacePaths)

	ev := agents.Event{
		Kind:      kind,
		Agent:     "agy",
		SessionID: p.ConversationID,
		WorkDir:   workDir,
	}

	switch kind {
	case agents.KindPostRead:
		if p.Error != "" || p.ToolCall == nil || p.ToolCall.Name != "read_file" {
			return ev, nil
		}
		var args toolArgs
		if len(p.ToolCall.Args) > 0 && json.Unmarshal(p.ToolCall.Args, &args) == nil && args.Path != "" {
			ev.FilePath = resolveToolPath(args.Path, workDir)
			ev.ReadRanged = positiveFloat(args.StartLine) || positiveFloat(args.EndLine) || positiveFloat(args.ByteOffset)
		}
	case agents.KindPostEdit:
		if p.Error != "" || p.ToolCall == nil || (p.ToolCall.Name != "edit_file" && p.ToolCall.Name != "write_file") {
			return ev, nil
		}
		var args toolArgs
		if len(p.ToolCall.Args) > 0 && json.Unmarshal(p.ToolCall.Args, &args) == nil && args.Path != "" {
			ev.FilePath = resolveToolPath(args.Path, workDir)
		}
	case agents.KindShell:
		if p.Error != "" || p.ToolCall == nil || p.ToolCall.Name != "run_command" {
			return ev, nil
		}
		var args toolArgs
		if len(p.ToolCall.Args) > 0 && json.Unmarshal(p.ToolCall.Args, &args) == nil {
			ev.Command = args.CommandLine
			ev.CWD = workDir
		}
	case agents.KindStop:
		ev.StopActive = p.ContinuationActive || p.ExecutionNum > 0 || !isNormalTermination(p.TerminationReason)
	}
	return ev, nil
}

// Encode emits agy's protojson-compatible response for kind. PostToolUse
// events enqueue any advisory context for the next PreInvocation and always
// emit {}.
func (a *Adapter) Encode(kind agents.EventKind, out io.Writer, res agents.Result) error {
	switch kind {
	case agents.KindSessionStart:
		if base, err := a.pendingBase(); err == nil {
			prunePending(base, a.now(), pendingTTL)
		}
		if res.Context != "" {
			return writeInjectSteps(out, res.Context)
		}
		return writeEmpty(out)
	case agents.KindPostEdit, agents.KindShell, agents.KindPostRead:
		var enqueueErr error
		if res.Context != "" && a.conversationID != "" {
			enqueueErr = a.enqueuePending(a.conversationID, pendingItem{
				Kind:    "hint",
				StepIdx: a.stepIdx,
				Text:    res.Context,
			})
		}
		if err := writeEmpty(out); err != nil {
			return err
		}
		return enqueueErr
	case agents.KindStop:
		if res.Block {
			return json.NewEncoder(out).Encode(map[string]any{
				"decision": "continue",
				"reason":   res.Reason,
			})
		}
		a.clearPending(a.conversationID)
		return writeEmpty(out)
	default:
		return writeEmpty(out)
	}
}

// EnqueueRead handles agy's PostToolUse(read_file) without opening git or
// SQLite: it captures the read-time file stamp and queues a pending read item
// for PreInvocation, always emitting {}.
func (a *Adapter) EnqueueRead(in io.Reader, out io.Writer) error {
	p, err := decodePayload(in)
	if err != nil {
		_ = writeEmpty(out)
		return err
	}
	if p.Error != "" || p.ToolCall == nil || p.ToolCall.Name != "read_file" ||
		p.ConversationID == "" || !agents.Wanted(agents.KindPostRead, features.Load()) {
		return writeEmpty(out)
	}
	var args toolArgs
	if len(p.ToolCall.Args) == 0 || json.Unmarshal(p.ToolCall.Args, &args) != nil || args.Path == "" {
		return writeEmpty(out)
	}
	workDir := resolveWorkDir(p.CWD, p.WorkspacePaths)
	filePath := resolveToolPath(args.Path, workDir)

	var hasStamp bool
	var size, mtime int64
	if info, statErr := os.Stat(filePath); statErr == nil {
		hasStamp = true
		size = info.Size()
		mtime = info.ModTime().UnixNano()
	}

	enqueueErr := a.enqueuePending(p.ConversationID, pendingItem{
		Kind:           "read",
		StepIdx:        p.StepIdx,
		FilePath:       filePath,
		ReadRanged:     positiveFloat(args.StartLine) || positiveFloat(args.EndLine) || positiveFloat(args.ByteOffset),
		TranscriptPath: p.TranscriptPath,
		WorkDir:        workDir,
		HasFileStamp:   hasStamp,
		FileSize:       size,
		FileModTime:    mtime,
	})
	if err := writeEmpty(out); err != nil {
		return err
	}
	return enqueueErr
}

// PreInvocation combines task hints on the first invocation with pending hints,
// enriches reads from the flushed transcript, runs PostRead handling, and
// injects the combined advisory context via injectSteps.
func (a *Adapter) PreInvocation(ctx context.Context, open func(agents.Event) (*app.App, error), in io.Reader, out io.Writer) error {
	p, err := decodePayload(in)
	if err != nil {
		_ = writeEmpty(out)
		return err
	}
	if p.ConversationID == "" {
		return writeEmpty(out)
	}
	items, err := a.drainPending(p.ConversationID)
	if err != nil {
		_ = writeEmpty(out)
		return err
	}
	task := p.InvocationNum == 0 && agents.HasTaskClues(p.LastUserInput)
	if len(items) == 0 && !task {
		return writeEmpty(out)
	}
	f := features.Load()
	task = task && agents.Wanted(agents.KindTaskContext, f)
	reads := agents.Wanted(agents.KindPostRead, f)
	wantedSteps := map[int]bool{}
	transcriptPath := p.TranscriptPath
	workDir := resolveWorkDir(p.CWD, p.WorkspacePaths)
	for _, it := range items {
		if reads && it.Kind == "read" {
			wantedSteps[it.StepIdx] = true
			if transcriptPath == "" && it.TranscriptPath != "" {
				transcriptPath = it.TranscriptPath
			}
		}
		if workDir == "" && it.WorkDir != "" {
			workDir = it.WorkDir
		}
	}

	ev := agents.Event{Kind: agents.KindPostRead, Agent: "agy", SessionID: p.ConversationID, WorkDir: workDir}
	if task {
		ev.Kind, ev.Prompt = agents.KindTaskContext, p.LastUserInput
	} else if len(wantedSteps) == 0 {
		return emitCombined(out, collectHints(items))
	}
	appInst, openErr := open(ev)
	if openErr != nil || appInst == nil {
		// Preserve any already-computed post-edit/shell hints even if the store failed to open.
		if emitErr := emitCombined(out, collectHints(items)); emitErr != nil {
			return emitErr
		}
		return openErr
	}

	var steps map[int]string
	if len(wantedSteps) > 0 {
		steps = loadTranscriptSteps(transcriptPath, wantedSteps)
	}
	var parts []string
	if task {
		if res, err := agents.Handle(ctx, appInst, ev); err == nil && res.Context != "" {
			parts = append(parts, res.Context)
		}
	}
	parts = append(parts, pendingHints(ctx, appInst, ev, items, steps, reads)...)
	return emitCombined(out, parts)
}

// Preserve the order of queued hints and reads. Reads can only be enriched
// once Antigravity has flushed the corresponding transcript steps.
func pendingHints(ctx context.Context, appInst *app.App, ev agents.Event, items []pendingItem, steps map[int]string, reads bool) []string {
	var parts []string
	for _, it := range items {
		switch it.Kind {
		case "hint":
			if it.Text != "" {
				parts = append(parts, it.Text)
			}
		case "read":
			if !reads {
				continue
			}
			readEv := agents.Event{
				Kind:       agents.KindPostRead,
				Agent:      "agy",
				SessionID:  ev.SessionID,
				FilePath:   it.FilePath,
				ReadRanged: it.ReadRanged,
				WorkDir:    ev.WorkDir,
				ReadFileStamp: agents.FileStamp{
					Known:   true,
					Valid:   it.HasFileStamp,
					Size:    it.FileSize,
					ModTime: it.FileModTime,
				},
			}
			if content, ok := steps[it.StepIdx]; ok {
				body, first, last, total := extractReadOutput(content)
				readEv.ToolResult = body
				readEv.ReadFirst = first
				readEv.ReadLast = last
				readEv.ReadTotalLines = total
			}
			res, handleErr := agents.Handle(ctx, appInst, readEv)
			if handleErr == nil && res.Context != "" {
				parts = append(parts, res.Context)
			}
		}
	}
	return parts
}

func collectHints(items []pendingItem) []string {
	var parts []string
	for _, it := range items {
		if it.Kind == "hint" && it.Text != "" {
			parts = append(parts, it.Text)
		}
	}
	return parts
}

func emitCombined(out io.Writer, parts []string) error {
	combined := strings.Join(parts, "\n\n")
	if combined == "" {
		return writeEmpty(out)
	}
	return writeInjectSteps(out, combined)
}

func writeInjectSteps(out io.Writer, msg string) error {
	return json.NewEncoder(out).Encode(map[string]any{
		"injectSteps": []any{
			map[string]any{
				"systemMessage": map[string]any{
					"systemMessage": msg,
				},
			},
		},
	})
}

func writeEmpty(out io.Writer) error {
	_, err := io.WriteString(out, "{}\n")
	return err
}
