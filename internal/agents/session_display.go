package agents

import (
	"context"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/memory"
)

// A session can show a mix of workspace records and records from several
// checkouts. Preserve the source all the way through formatting and resume.
type sessionDisplay struct {
	src int // index in the covered repos, or srcWorkspace
	memory.Display
}

type sessionPage []sessionDisplay

func (p *sessionPage) add(src int, r *memory.Record, title, body string) {
	if r.ID == "" {
		return
	}
	field := memory.ShownTitle
	if body != "" {
		field = memory.ShownBody
		if body != r.Body {
			field = memory.ShownExcerpt
		}
	}
	*p = append(*p, sessionDisplay{src, memory.NewDisplay(r.ID, field, title, body)})
}

func (p sessionPage) contains(id string) bool {
	for _, d := range p {
		if d.ID == id {
			return true
		}
	}
	return false
}

// record runs once on the final page. The conversation ledger also uses
// the displayed IDs to suppress duplicate suggestions in subsequent hooks.
func (p sessionPage) record(ctx, writes context.Context, a *app.App, scope string, repos ...*app.RepoContext) {
	ids := make([]string, 0, len(p))
	bySource := make(map[int][]memory.Display)
	for _, d := range p {
		ids = append(ids, d.ID)
		bySource[d.src] = append(bySource[d.src], d.Display)
	}
	for src, displays := range bySource {
		if src == srcWorkspace {
			_ = a.Workspace.Engine.NoteDisplayed(writes, memory.SessionDisplay, displays)
		} else {
			_ = repos[src].Engine.NoteDisplayed(writes, memory.SessionDisplay, displays)
		}
	}
	markSurfaced(ctx, a, scope, ids)
}
