package mcp

import (
	"strings"

	"github.com/gerwim/recarto/internal/configsearch"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/terms"
)

// Keep the original question for memory recall and scope. The code
// search may focus on one clause without erasing a request for history.
type taskRequest struct {
	tools               Catalogue
	in                  TaskContextInput
	clues               graph.TaskHints
	settings            *configsearch.Query
	candidate           *TaskSymbol
	code, literal       string
	history, cause, fix bool
}

func planTask(in TaskContextInput, passages bool) taskRequest {
	request := terms.ParseRequest(in.Task)
	question := request.Text
	r := taskRequest{in: in, code: request.Text}
	if passages && !in.Overview {
		r.code = terms.Focus(request.Text)
	}
	if in.Overview {
		r.clues.ExcludeTests = request.ExcludeTests
	} else {
		r.literal, request.Text = terms.LiteralLookup(request.Text)
		r.clues = graph.ParseTaskRequest(request)
		if len(r.clues.Names) != 0 || r.clues.TypeQuestion() || r.clues.Direction != "" || r.clues.Definition {
			r.literal = ""
		}
		// An explicit manifest or build declaration can also contain a
		// quoted phrase. Preserve its scope before searching indexed code.
		if len(r.clues.Files) == 0 && !r.clues.TypeQuestion() && r.clues.Direction == "" {
			if q, ok := configsearch.Plan(question); ok {
				r.settings = &q
				r.literal = ""
			}
		}
	}
	// Fold before splitting so an identifier such as FixOrder doesn't
	// switch the requested field. Keep the existing default for bugs.
	r.history, r.cause, r.fix = hintFocus(request.Text)
	return r
}

func hintFocus(text string) (history, cause, fix bool) {
	for _, word := range terms.Words(strings.ToLower(text)) {
		switch word {
		case "decision", "decisions", "recorded", "history", "memory", "memories", "rationale":
			history = true
		case "why", "cause", "caused", "diagnosis":
			cause = true
		case "fix", "fixed", "repair", "solution":
			fix = true
		}
	}
	return
}
