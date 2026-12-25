package mcp

import (
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/parse/grammar"
)

func TestGraphLanguageFilters(t *testing.T) {
	sv := newTestApp(t, "main").Served()
	for tool, values := range map[string][]any{
		"search_graph":   inputSchema[SearchGraphInput](sv).Properties["language"].Enum,
		"search_content": inputSchema[SearchContentInput](sv).Properties["language"].Enum,
		"query_graph":    queryGraphSchema(sv).Properties["language"].Enum,
	} {
		var got []string
		for _, v := range values {
			got = append(got, v.(string))
		}
		if !slices.Equal(got, grammar.IDs()) {
			t.Errorf("%s language enum = %v, want %v", tool, got, grammar.IDs())
		}
	}
}

func TestRecordMemorySchemaHasSupersedesIDsAndNoClusterTool(t *testing.T) {
	a := newTestApp(t, "main")
	sc := recordMemorySchema(a.Served())
	if sc.Properties["supersedes_id"] == nil || sc.Properties["supersedes_id"].Type != "string" {
		t.Fatalf("unexpected supersedes_id schema: %+v", sc.Properties["supersedes_id"])
	}
	supIDs := sc.Properties["supersedes_ids"]
	isArray := supIDs != nil && (supIDs.Type == "array" || slices.Contains(supIDs.Types, "array"))
	if !isArray || supIDs.Items == nil || supIDs.Items.Type != "string" {
		t.Fatalf("unexpected supersedes_ids schema: %+v", supIDs)
	}
	for _, tool := range listTools(t, a) {
		if strings.Contains(tool.Name, "cluster") || strings.Contains(tool.Name, "compact") {
			t.Fatalf("unexpected cluster/compact MCP tool registered: %q", tool.Name)
		}
	}
}

func TestRecordMemorySchemaHasKindEnum(t *testing.T) {
	sc := recordMemorySchema(newTestApp(t, "main").Served())
	p := sc.Properties["kind"]
	if p == nil {
		t.Fatal("no kind property")
	}
	if len(p.Enum) != len(memory.AllKinds) {
		t.Fatalf("enum len = %d, want %d", len(p.Enum), len(memory.AllKinds))
	}
	got := map[string]bool{}
	for _, v := range p.Enum {
		got[v.(string)] = true
	}
	if !got["todo"] {
		t.Error("kind enum missing todo")
	}
}

func TestTraceAndQueryEnums(t *testing.T) {
	a := newTestApp(t, "main")
	if got := traceCallPathSchema(a.Served()).Properties["direction"].Enum; len(got) != 2 {
		t.Errorf("direction enum = %v, want 2 values", got)
	}
	if got := queryGraphSchema(a.Served()).Properties["edge_direction"].Enum; len(got) != 2 {
		t.Errorf("edge_direction enum = %v, want 2 values", got)
	}
}
