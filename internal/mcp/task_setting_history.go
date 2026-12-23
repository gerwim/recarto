package mcp

import (
	"context"
	"slices"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/configsearch"
	"github.com/gerwim/recarto/internal/memory"
)

// A file name in a shared workspace does not identify a repository.
// Retrieve decisions only for live declarations actually sent to the
// agent. A historical decision must never supply a missing value.
func (r taskRequest) settingDecisions(ctx context.Context, a *app.App, repos []repoState, visible map[*app.RepoContext][]configsearch.Match, out *TaskContextOutput, budget int, page memoryPage) error {
	var selected []*app.RepoContext
	byEngine := make(map[*memory.Engine][]configsearch.Match)
	for _, repo := range repos {
		if rows := visible[repo.rc]; len(rows) > 0 {
			selected = append(selected, repo.rc)
			byEngine[repo.rc.Engine] = rows
		}
	}
	if a.Workspace != nil && len(repos) == 1 && len(a.Repos) <= 1 {
		byEngine[a.Workspace.Engine] = visible[repos[0].rc]
	}
	ranked, partial, err := rankedIn(ctx, a, selected, func(rc *app.RepoContext) memory.RecallQuery {
		var rows []configsearch.Match
		if rc != nil {
			rows = visible[rc]
		} else {
			rows = byEngine[a.Workspace.Engine]
		}
		var files []string
		for _, row := range rows {
			if !slices.Contains(files, row.Path) {
				files = append(files, row.Path)
			}
		}
		return memory.RecallQuery{TaskHint: r.in.Task, Files: files, LiveFiles: files,
			Kind: memory.KindDecision, Limit: taskMemoryLimit, NoRefExpansion: true, LexicalOnly: true,
			Accept: func(record *memory.Record) bool { return decisionPath(record, rows) != "" }}
	})
	if err != nil {
		return err
	}
	out.Truncated = out.Truncated || partial
	seen := map[*memory.Engine][]string{}
	for _, note := range ranked {
		file := decisionPath(note.Record, byEngine[note.engine])
		if file == "" || slices.Contains(seen[note.engine], file) {
			continue
		}
		item := taskMemory(note, r)
		item.For = file
		if item.Caveat == "" {
			item.Caveat = "Historical decision. Verify against current settings."
		}
		out.displayMemory(note.engine, item, budget, page)
		seen[note.engine] = append(seen[note.engine], file)
	}
	return nil
}

// Declaration keys aren't code symbols. A symbol-anchored record is
// unsafe to attribute based on a matching file alone.
func decisionPath(record *memory.Record, rows []configsearch.Match) string {
	for _, ref := range record.Refs {
		if ref.Type == memory.RefSymbol {
			return ""
		}
	}
	for _, row := range rows {
		if slices.ContainsFunc(record.Refs, func(ref memory.Ref) bool {
			return ref.Type == memory.RefFile && ref.Value == row.Path
		}) && row.MentionedIn(record.Title+" "+record.Body) {
			return row.Path
		}
	}
	return ""
}
