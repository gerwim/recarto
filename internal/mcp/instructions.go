package mcp

import (
	"strings"

	"github.com/gerwim/recarto/internal/features"
)

// Choose follow-up advice before budgeting the row. Only server-provided
// instructions vary with the catalogue, never the user's question or code.
func (tools Catalogue) hint(full, single string) string {
	if tools != AllTools {
		return single
	}
	return full
}

// coreHint keeps follow-ups to core tools (get_code_snippet, search_content)
// active in both AllTools and CoreTools while omitting them in TaskOnly.
func (tools Catalogue) coreHint(core, single string) string {
	if tools == TaskOnly {
		return single
	}
	return core
}

// serverInstructions is the usage text the server returns in its initialize
// reply for the features in f. It names only tools newServer registers under f.
func (tools Catalogue) serverInstructions(f features.Set) string {
	if tools == TaskOnly {
		if !f.On(features.GraphTools) {
			return ""
		}
		return "For repository questions, pass the original question to the `recarto` MCP server's `get_task_context` with `evidence=\"auto_v1\"`. Read files or search for missing evidence."
	}
	if tools == CoreTools {
		if !f.On(features.MemoryTools) && !f.On(features.GraphTools) {
			return ""
		}
		var b strings.Builder
		b.WriteString("Use the `recarto` MCP server.")
		if f.On(features.GraphTools) {
			b.WriteString(" First pass the original question to `get_task_context` with `evidence=\"auto_v1\"`. Fill gaps via `search_graph`, `get_code_snippet` or `search_content`.")
		}
		if f.On(features.MemoryTools) {
			b.WriteString(" Use `recall_memory` for history (`get_memory` for details) and `record_memory` or `record_bug` for lessons.")
		}
		return b.String()
	}
	var b strings.Builder
	if !f.On(features.MemoryTools) && !f.On(features.GraphTools) && !f.On(features.IssueReports) {
		return ""
	}
	b.WriteString("Use the `recarto` MCP server.")
	if f.On(features.GraphTools) {
		b.WriteString(" First pass the original question to `get_task_context` with `evidence=\"auto_v1\"`. Use `overview=true` for maps; fill gaps via `search_graph` or `get_code_snippet`.")
	}
	if f.On(features.MemoryTools) {
		b.WriteString(" Use `recall_memory` for history, `record_memory` for lessons, `rate_memory` for corrections.")
	}
	if f.On(features.IssueReports) && !f.On(features.MemoryTools) && !f.On(features.GraphTools) {
		b.WriteString(" `report_recarto_issue` sends feedback to the maintainer.")
	}
	return b.String()
}
