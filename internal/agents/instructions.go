package agents

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/gerwim/recarto/internal/features"
)

// Delimiters bounding recarto's managed block inside an instructions file, so a
// re-run replaces only that block and preserves the user's other content.
const (
	recartoBlockBegin = "<!-- recarto:begin -->"
	recartoBlockEnd   = "<!-- recarto:end -->"
)

// The features each part of the instructions needs on.
var (
	needsMemory = []*features.Feature{features.MemoryTools}
	needsTodos  = []*features.Feature{features.MemoryTools, features.Todos}
	needsGraph  = []*features.Feature{features.GraphTools}
	needsIssues = []*features.Feature{features.IssueReports}
	// needsAnyTool lists the features that register at least one MCP tool.
	needsAnyTool = []*features.Feature{features.MemoryTools, features.GraphTools, features.IssueReports}
)

// instructionParts is the guidance written to each host's instructions file
// (AGENTS.md at repo scope; the host's global instructions file at user scope),
// in order. A part is written only when every feature in needs is on and, when
// anyOf is set, at least one feature in anyOf is on: those are the features
// that register the MCP tools it names (mcp.NewServer).
var instructionParts = []struct {
	needs []*features.Feature
	anyOf []*features.Feature
	text  string
}{
	{nil, nil, "# Recarto\n\nThis repo uses **Recarto** for memory that persists across sessions"},
	{needsGraph, nil, " and a code graph"},
	{nil, nil, "."},
	{nil, needsAnyTool, "\n\nUse the `recarto` MCP server on demand. Skip redundant lookups.\n"},
	{needsGraph, nil, "\n- Start with `get_task_context` for code and settings"},
	{[]*features.Feature{features.GraphTools, features.MemoryTools}, nil, ", plus memories and bugs"},
	{needsGraph, nil, ". Pass the original question as `task` with `evidence=\"auto_v1\"`. Use `include_snippet=true` for one body or `evidence=\"passages_v1\"` for related steps. Optional API hints go in `candidate_symbols`.\n- Map features with `overview=true`. Fill gaps with `get_code_snippet`. Use `search_graph` for symbols, `get_file_outline` for structure and `search_content` for text.\n- Check callers and tests via `analyze_impact`. Verify links via `find_references` or `trace_call_path`.\n- Use `find_implementations` for subtypes, `find_annotated` for attributes, `query_graph` for filters, `get_architecture` for modules and `get_graph_delta` for changes."},
	{needsMemory, nil, "\n- Find history via `recall_memory`, `search_bugs` or `list_memory`. Check that notes support each claim. Use `get_memory` for details, `rate_memory` for feedback and `forget_memory` for errors.\n- Save lessons with `record_memory` and fixes with `record_bug`. Anchor each bug, decision or do-not-repeat to files or symbols so it returns when code is read or edited.\n- Record a `preference` only when a clear correction or explicit style or workflow choice applies to future tasks."},
	{needsTodos, nil, "\n- Track work as a `todo`. Close it with `complete_todo`."},
	{needsIssues, nil, "\n- Use `report_recarto_issue` for Recarto problems. Omit private code."},
}

// Instructions returns the guidance for the features in s, naming only the
// MCP tools s leaves registered. A nil s has every feature on.
func Instructions(s features.Set) string {
	var b strings.Builder
	for _, p := range instructionParts {
		on := true
		for _, f := range p.needs {
			on = on && s.On(f)
		}
		anyOn := len(p.anyOf) == 0
		for _, f := range p.anyOf {
			anyOn = anyOn || s.On(f)
		}
		if on && anyOn {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// WriteInstructionsBlock inserts or replaces the recarto-delimited block in the
// file at path with the guidance for the features in s (creating the file and
// its parents if absent), preserving other content. Re-running rewrites only
// the block.
func WriteInstructionsBlock(path string, s features.Set) error {
	return writeInstructions(path, Instructions(s))
}

// CoreInstructions returns compact guidance for `recarto serve --core`, naming
// only the 8 core MCP tools enabled by s.
func CoreInstructions(s features.Set) string {
	var b strings.Builder
	b.WriteString("# Recarto\n\nThis repo uses **Recarto** for memory that persists across sessions")
	if s.On(features.GraphTools) {
		b.WriteString(" and a code graph")
	}
	b.WriteString(".")
	if !s.On(features.MemoryTools) && !s.On(features.GraphTools) {
		return b.String()
	}
	b.WriteString("\n\nUse the `recarto` MCP server on demand. Skip redundant lookups.\n")
	if s.On(features.GraphTools) {
		b.WriteString("\n- Start with `get_task_context` for code and settings")
		if s.On(features.MemoryTools) {
			b.WriteString(", plus memories and bugs")
		}
		b.WriteString(". Pass the original question as `task` with `evidence=\"auto_v1\"`. Use `include_snippet=true` for one body or `evidence=\"passages_v1\"` for related steps. Optional API hints go in `candidate_symbols`.")
		b.WriteString("\n- Map features with `overview=true`. Fill gaps with `get_code_snippet`, `search_graph` for symbols, and `search_content` for text.")
	}
	if s.On(features.MemoryTools) {
		b.WriteString("\n- Find history via `recall_memory` and check details with `get_memory`. Save lessons with `record_memory` and fixes with `record_bug`. Anchor each bug, decision or do-not-repeat to files or symbols so it returns when code is read or edited.")
		b.WriteString("\n- Record a `preference` only when a clear correction or explicit style or workflow choice applies to future tasks.")
	}
	return b.String()
}

// WriteInstructions installs only guidance supported by the selected server.
func (p Paths) WriteInstructions(path string, s features.Set) error {
	if p.TaskOnly {
		return writeInstructions(path, "# Recarto\n\nFor missing repository facts, use the `recarto` MCP server's "+
			"`get_task_context`. Pass the original question as `task` with `evidence=\"auto_v1\"`. "+
			"Read or search files only for gaps. Verify claims against the returned evidence.")
	}
	if p.Core {
		return writeInstructions(path, CoreInstructions(s))
	}
	return WriteInstructionsBlock(path, s)
}

func writeInstructions(path, text string) error {
	block := recartoBlockBegin + "\n" + text + "\n" + recartoBlockEnd + "\n"

	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	src := string(existing)

	if i := strings.Index(src, recartoBlockBegin); i >= 0 {
		if j := strings.Index(src, recartoBlockEnd); j > i {
			src = src[:i] + strings.TrimRight(block, "\n") + src[j+len(recartoBlockEnd):]
			return writeFile(path, src)
		}
	}
	// Append, separating from any prior content by a blank line.
	if len(src) > 0 {
		if !strings.HasSuffix(src, "\n") {
			src += "\n"
		}
		src += "\n"
	}
	return writeFile(path, src+block)
}

// writeFile writes content to path, creating parent directories.
func writeFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}
