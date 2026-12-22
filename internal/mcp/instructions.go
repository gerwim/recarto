package mcp

import (
	"strings"

	"github.com/gerwim/recarto/internal/features"
)

// serverInstructions is the usage text the server returns in its initialize
// reply for the features in f. It names only tools newServer registers under f.
func serverInstructions(f features.Set) string {
	var b strings.Builder
	if !f.On(features.MemoryTools) && !f.On(features.GraphTools) && !f.On(features.IssueReports) {
		return ""
	}
	b.WriteString("Use the `recarto` MCP server for missing context.")
	if f.On(features.GraphTools) {
		b.WriteString(" Start with `get_task_context` (`overview=true` for a feature). Check gaps via `search_graph` or `get_code_snippet`.")
	}
	if f.On(features.MemoryTools) {
		b.WriteString(" Use `recall_memory` for history, `record_memory` for durable lessons, `rate_memory` for corrections.")
	}
	if f.On(features.IssueReports) && !f.On(features.MemoryTools) && !f.On(features.GraphTools) {
		b.WriteString(" `report_recarto_issue` sends feedback to the maintainer.")
	}
	return b.String()
}
