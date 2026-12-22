package mcp

import (
	"slices"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/parse/grammar"
)

// inputSchema builds the input schema for In that a server offering sv has,
// panicking on the (compile-time-impossible) reflection error so callers stay
// expression-simple.
func inputSchema[In any](sv app.Served) *jsonschema.Schema {
	s, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err)
	}
	// Without RECARTO_REPOS extras, repo can only name the current repo, so it
	// would cost every tool definition context for nothing.
	if !sv.Repos {
		dropProperty(s, "repo")
	}
	// All three graph filters accept the IDs produced by the parser registry.
	if s.Properties["language"] != nil {
		withEnum(s, "language", grammar.IDs()...)
	}
	return s
}

// dropProperty removes one property from s. Callers only drop omitempty
// fields, so Required never lists them.
func dropProperty(s *jsonschema.Schema, name string) {
	delete(s.Properties, name)
	s.PropertyOrder = slices.DeleteFunc(s.PropertyOrder, func(p string) bool { return p == name })
}

// withEnum sets a JSON-Schema enum on one property, turning a free-text string
// field into a closed set the client validates and the model sees explicitly.
func withEnum(s *jsonschema.Schema, field string, vals ...string) *jsonschema.Schema {
	if p := s.Properties[field]; p != nil {
		for _, v := range vals {
			p.Enum = append(p.Enum, any(v))
		}
	}
	return s
}

// kindStrings lists the kinds record_memory takes: todo only while f has the
// todos feature on.
func kindStrings(f features.Set) []string {
	var out []string
	for _, k := range memory.AllKinds {
		if k != memory.KindTodo || f.On(features.Todos) {
			out = append(out, string(k))
		}
	}
	return out
}

func recordMemorySchema(sv app.Served) *jsonschema.Schema {
	s := withEnum(inputSchema[RecordMemoryInput](sv), "kind", kindStrings(sv.Features)...)
	// scope only chooses a store when a workspace store exists.
	if !sv.Workspace {
		dropProperty(s, "scope")
		return s
	}
	return withEnum(s, "scope", scopeRepo, scopeWorkspace)
}

func traceCallPathSchema(sv app.Served) *jsonschema.Schema {
	return withEnum(inputSchema[TraceCallPathInput](sv), "direction", "callers", "callees")
}

func queryGraphSchema(sv app.Served) *jsonschema.Schema {
	return withEnum(inputSchema[QueryGraphInput](sv), "edge_direction", "in", "out")
}

func reportRecartoIssueSchema(sv app.Served) *jsonschema.Schema {
	return withEnum(inputSchema[ReportRecartoIssueInput](sv), "signal_type",
		"error", "quality", "friction", "gap")
}
