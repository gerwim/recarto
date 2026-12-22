package mcp

import (
	"strings"

	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/terms"
)

// Keep the original question for memory recall and scope. The code
// search may focus on one clause without erasing a request for history.
type taskRequest struct {
	in                  TaskContextInput
	clues               graph.TaskHints
	code, literal       string
	history, cause, fix bool
}

func planTask(in TaskContextInput, passages bool) taskRequest {
	request := terms.ParseRequest(in.Task)
	r := taskRequest{in: in, code: request.Text}
	if passages && !in.Overview {
		r.code = terms.Focus(request.Text)
		r.literal, request.Text = terms.LiteralLookup(request.Text)
	}
	if in.Overview {
		r.clues.ExcludeTests = request.ExcludeTests
	} else {
		r.clues = graph.ParseTaskRequest(request)
		if len(r.clues.Names) != 0 || r.clues.TypeQuestion() || r.clues.Direction != "" || r.clues.Definition {
			r.literal = ""
		}
	}
	// Fold before splitting so an identifier such as FixOrder doesn't
	// switch the requested field. Keep the existing default for bugs.
	for _, word := range terms.Words(strings.ToLower(request.Text)) {
		switch word {
		case "decision", "decisions", "recorded", "history", "memory", "memories", "rationale":
			r.history = true
		case "why", "cause", "caused", "diagnosis":
			r.cause = true
		case "fix", "fixed", "repair", "solution":
			r.fix = true
		}
	}
	return r
}
