package mcp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

func searchGraphServed(ctx context.Context, a *app.App, in SearchGraphInput) (SearchGraphOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return SearchGraphOutput{}, err
	}
	out := SearchGraphOutput{Results: []GraphSymbol{}, Notes: replyNotes(rs, nil, nil)}
	exact := make([][]GraphSymbol, len(rs))
	other := make([][]GraphSymbol, len(rs))
	var bestDefinition float64
	for i, s := range rs {
		if s.empty {
			continue
		}
		hits, err := s.rc.Graph.SearchGuided(ctx, s.rc.Git.Worktree, in.Query, in.CandidateSymbols, in.Kind, in.Language, in.Limit)
		if err != nil {
			return SearchGraphOutput{}, fmt.Errorf("%s: %w", s.label, err)
		}
		for _, r := range hits {
			result := searchSymbol(r, in.IncludeRefs)
			result.Repo = s.label
			if r.DirectMatch() {
				if r.DefinitionMatch() && len(in.CandidateSymbols) == 0 {
					bestDefinition = max(bestDefinition, result.Score)
				}
				exact[i] = append(exact[i], result)
			} else {
				other[i] = append(other[i], result)
			}
		}
	}
	// Explicit definitions use the same path, name and kind weights
	// everywhere. Omit fallback matches from other repositories.
	if bestDefinition > 0 {
		for i, rows := range exact {
			if len(rows) > 0 && rows[0].Score < bestDefinition {
				exact[i] = nil
			}
		}
		out.Results = appendInTurn(out.Results, exact, in.Limit)
		return out, nil
	}
	// Repositories have different score distributions. Alternate by
	// rank within each group, then apply the shared limit. Capping each
	// repo's share first can discard the only literal match.
	out.Results = appendInTurn(out.Results, exact, in.Limit)
	out.Results = appendInTurn(out.Results, other, in.Limit)
	return out, nil
}

func appendInTurn[T any](out []T, parts [][]T, limit int) []T {
	for round := 0; len(out) < limit; round++ {
		start := len(out)
		for _, part := range parts {
			if round < len(part) {
				out = append(out, part[round])
				if len(out) == limit {
					return out
				}
			}
		}
		if len(out) == start {
			break
		}
	}
	return out
}

func queryGraphServed(ctx context.Context, a *app.App, in QueryGraphInput, spec graph.QuerySpec) (QueryGraphOutput, error) {
	if spec.IsEmpty() {
		return QueryGraphOutput{}, graph.ErrEmptyQuery
	}
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return QueryGraphOutput{}, err
	}
	targets := rs
	var paths []app.OwnedFile
	if in.Path != "" {
		owned := app.OwnedFiles(a.Repos, in.Path)
		switch len(owned) {
		case 0:
			return QueryGraphOutput{Nodes: []GraphSymbol{}, Hint: noFileHint(in.Path, servedLabels(rs)), Notes: replyNotes(rs, nil, nil)}, nil
		case 1:
			owner := stateFor(rs, owned[0].Repo)
			if owner.empty {
				out := queryOut(nil, "")
				out.Repo, out.Notes = owner.label, replyNotes(rs, map[*app.RepoContext]bool{owner.rc: true}, nil)
				return out, nil
			}
			spec.Path = owned[0].Rel
			out, err := queryIn(ctx, owner.rc, spec, owner.hint())
			if err != nil {
				return QueryGraphOutput{}, err
			}
			out.Repo, out.Notes = owner.label, replyNotes(rs, map[*app.RepoContext]bool{owner.rc: true}, nil)
			return out, nil
		default:
			paths = owned
			targets = make([]repoState, len(owned))
			for i, f := range owned {
				targets[i] = stateFor(rs, f.Repo)
			}
		}
	}
	parts, more, err := gather(targets, in.Limit, func(i int, s repoState, limit int) ([]graph.QueryNode, error) {
		q := spec
		q.Limit = limit
		if len(paths) > 0 {
			q.Path = paths[i].Rel
		}
		return s.rc.Graph.Query(ctx, s.rc.Git.Worktree, q)
	})
	if err != nil {
		return QueryGraphOutput{}, err
	}
	out := QueryGraphOutput{Nodes: []GraphSymbol{}, Notes: replyNotes(rs, nil, nil)}
	mapped := make([][]GraphSymbol, len(parts))
	for i, nodes := range parts {
		rows := make([]GraphSymbol, 0, len(nodes))
		for _, n := range nodes {
			name, qual := canonicalIdentifier(n.Name, n.QualifiedName)
			rows = append(rows, GraphSymbol{Repo: targets[i].label, Name: name, QualifiedName: qual, Kind: n.Kind, Path: n.Path, Signature: n.Signature, Line: n.Line})
		}
		mapped[i] = rows
	}
	out.Nodes = appendInTurn(out.Nodes, mapped, in.Limit)
	out.Count = len(out.Nodes)
	out.Truncated = more
	if more {
		out.Hint = sharedCapHint(a)
	} else if out.Count == in.Limit && len(targets) > 1 {
		out.Hint = "The limit is shared across repositories."
	}
	return out, nil
}

func findImplementationsServed(ctx context.Context, a *app.App, in FindImplementationsInput) (FindImplementationsOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return FindImplementationsOutput{}, err
	}
	limit := effectiveLimit(in.Limit, graph.DefaultListLimit)
	resolved := make([][]ImplSymbol, len(rs))
	nameOnly := make([][]ImplSymbol, len(rs))
	totalAvail := 0
	for i, s := range rs {
		if s.empty {
			continue
		}
		rels, err := s.rc.Graph.Implementations(ctx, s.rc.Git.Worktree, in.Symbol, in.Direction, limit+1)
		if err != nil {
			return FindImplementationsOutput{}, fmt.Errorf("%s: %w", s.label, err)
		}
		totalAvail += len(rels)
		for _, r := range rels {
			sym := implementationSymbol(r, s.label)
			if r.NameOnly() {
				nameOnly[i] = append(nameOnly[i], sym)
			} else {
				resolved[i] = append(resolved[i], sym)
			}
		}
	}
	out := FindImplementationsOutput{Results: []ImplSymbol{}, Notes: replyNotes(rs, nil, nil)}
	out.Results = appendInTurn(out.Results, resolved, limit)
	out.Results = appendInTurn(out.Results, nameOnly, limit)
	out.Count = len(out.Results)
	out.Truncated = totalAvail > out.Count
	if out.Truncated {
		out.Hint = sharedCapHint(a)
	}
	return out, nil
}

func findAnnotatedServed(ctx context.Context, a *app.App, in FindAnnotatedInput) (FindAnnotatedOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return FindAnnotatedOutput{}, err
	}
	limit := effectiveLimit(in.Limit, graph.DefaultListLimit)
	parts, more, err := gather(rs, limit, func(_ int, s repoState, cap int) ([]graph.AnnotatedSymbol, error) {
		return s.rc.Graph.Annotated(ctx, s.rc.Git.Worktree, in.Attribute, cap)
	})
	if err != nil {
		return FindAnnotatedOutput{}, err
	}
	out := FindAnnotatedOutput{Results: []AnnotatedSym{}, Notes: replyNotes(rs, nil, nil)}
	mapped := make([][]AnnotatedSym, len(parts))
	for i, rels := range parts {
		rows := make([]AnnotatedSym, 0, len(rels))
		for _, r := range rels {
			name, qual := canonicalIdentifier(r.Name, r.QualifiedName)
			rows = append(rows, AnnotatedSym{Repo: rs[i].label, Name: name, QualifiedName: qual, Kind: r.Kind, Path: r.Path, Line: r.Line, Attribute: r.Attribute})
		}
		mapped[i] = rows
	}
	out.Results = appendInTurn(out.Results, mapped, limit)
	out.Count = len(out.Results)
	out.Truncated = more
	if more {
		out.Hint = sharedCapHint(a)
	}
	return out, nil
}

func effectiveLimit(n, fallback int) int {
	if n <= 0 {
		return fallback
	}
	return n
}

func stateFor(rs []repoState, rc *app.RepoContext) repoState { return *stateForPtr(rs, rc) }

func stateForPtr(rs []repoState, rc *app.RepoContext) *repoState {
	for i := range rs {
		if rs[i].rc == rc {
			return &rs[i]
		}
	}
	return nil
}

func sumInts(values []int) int {
	total := 0
	for _, n := range values {
		total += n
	}
	return total
}

func getArchitectureServed(ctx context.Context, a *app.App, in GetArchitectureInput) (GetArchitectureOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return GetArchitectureOutput{}, err
	}
	cap := effectiveLimit(in.Limit, graph.DefaultArchLimit)
	arches := make([]graph.Architecture, len(rs))
	for i, s := range rs {
		if s.empty {
			continue
		}
		arches[i], err = s.rc.Graph.Architecture(ctx, s.rc.Git.Worktree, in.Scope)
		if err != nil {
			return GetArchitectureOutput{}, fmt.Errorf("%s: %w", s.label, err)
		}
	}
	modAvail, depAvail := make([]int, len(rs)), make([]int, len(rs))
	sections := make([]ArchSection, len(rs))
	for i, s := range rs {
		sections[i] = ArchSection{Repo: s.label}
		if s.empty {
			sections[i].Note = emptyRepoNote
			continue
		}
		modAvail[i], depAvail[i] = len(arches[i].Modules), len(arches[i].Deps)
		sections[i].ModuleCount, sections[i].DepCount = modAvail[i], depAvail[i]
	}
	modShares, depShares := shareCap(modAvail, cap), shareCap(depAvail, cap)
	out := GetArchitectureOutput{Modules: []ArchModule{}, Deps: []ModuleDep{}, Sections: sections, Notes: replyNotes(rs, nil, nil)}
	for i, arch := range arches {
		mods, _, _, _, _ := graph.BudgetArchitecture(arch, modShares[i])
		if modShares[i] == 0 {
			mods = nil
		}
		_, deps, _, _, _ := graph.BudgetArchitecture(arch, depShares[i])
		if depShares[i] == 0 {
			deps = nil
		}
		for _, m := range mods {
			out.Modules = append(out.Modules, ArchModule{Repo: rs[i].label, Name: m.Name, Files: m.Files, Symbols: m.Symbols})
		}
		for _, d := range deps {
			out.Deps = append(out.Deps, ModuleDep{Repo: rs[i].label, From: d.From, To: d.To, Count: d.Count})
		}
		out.ModuleCount += modAvail[i]
		out.DepCount += depAvail[i]
	}
	out.Truncated = out.ModuleCount > len(out.Modules) || out.DepCount > len(out.Deps)
	if out.Truncated {
		out.Hint = sharedCapHint(a)
	}
	return out, nil
}

func getGraphDeltaServed(ctx context.Context, a *app.App, in GetGraphDeltaInput) (GetGraphDeltaOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return GetGraphDeltaOutput{}, err
	}
	cap := effectiveLimit(in.Limit, graph.DefaultListLimit)
	sections := make([]DeltaSection, len(rs))
	parts := make([][]graph.Delta, len(rs))
	avail := make([]int, len(rs))
	for i, s := range rs {
		sections[i] = DeltaSection{Repo: s.label}
		if s.empty {
			sections[i].Note = emptyRepoNote
			continue
		}
		r, ok, err := agents.LiveRange(ctx, a, s.rc, cap)
		if err != nil {
			return GetGraphDeltaOutput{}, fmt.Errorf("%s: %w", s.label, err)
		}
		if !ok {
			sections[i].Note = noBaselineNote
			continue
		}
		sections[i].BaselineAt = time.UnixMilli(r.Since).Format(time.RFC3339)
		parts[i], sections[i].Total = r.Deltas, r.Total
		avail[i] = sections[i].Total
	}
	shares := shareCap(avail, cap)
	out := GetGraphDeltaOutput{Deltas: []GraphDeltaEntry{}, Sections: sections, Notes: replyNotes(rs, nil, nil)}
	mapped := make([][]GraphDeltaEntry, len(parts))
	for i, deltas := range parts {
		rows := make([]GraphDeltaEntry, 0, min(len(deltas), shares[i]))
		for _, d := range deltas[:min(len(deltas), shares[i])] {
			rows = append(rows, GraphDeltaEntry{Repo: rs[i].label, Path: d.Path, QualifiedName: d.QualifiedName, Kind: d.Kind, Change: d.Change})
		}
		mapped[i] = rows
		out.Total += sections[i].Total
	}
	out.Deltas = appendInTurn(out.Deltas, mapped, cap)
	out.Count = len(out.Deltas)
	out.Truncated = out.Total > out.Count
	if out.Truncated {
		out.Hint = sharedCapHint(a)
	}
	return out, nil
}

func traceCallPathServed(ctx context.Context, a *app.App, in TraceCallPathInput) (TraceCallPathOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return TraceCallPathOutput{}, err
	}
	var found []repoState
	for _, s := range rs {
		if s.empty {
			continue
		}
		has, err := s.rc.Graph.HasSymbol(ctx, s.rc.Git.Worktree, "", in.Symbol)
		if err != nil {
			return TraceCallPathOutput{}, fmt.Errorf("%s: %w", s.label, err)
		}
		if has {
			found = append(found, s)
		}
	}
	if len(found) > 1 {
		return TraceCallPathOutput{Chains: [][]TraceHop{}, Repos: repoNames(found), Hint: severalReposHint(in.Symbol, found), Notes: replyNotes(rs, nil, nil)}, nil
	}
	switch len(found) {
	case 1:
		owner := found[0]
		out, err := traceIn(ctx, owner.rc, in, owner.hint())
		if err != nil {
			return TraceCallPathOutput{}, err
		}
		out.Repo, out.Notes = owner.label, replyNotes(rs, map[*app.RepoContext]bool{owner.rc: true}, nil)
		return out, nil
	default:
		parts := make([][]string, len(rs))
		for i, s := range rs {
			if s.empty {
				continue
			}
			trace, err := s.rc.Graph.TraceCallPath(ctx, s.rc.Git.Worktree, in.Symbol, in.Direction, in.Depth, in.MinConfidence)
			if err != nil {
				return TraceCallPathOutput{}, fmt.Errorf("%s: %w", s.label, err)
			}
			parts[i] = trace.Suggestions
		}
		avail := make([]int, len(parts))
		for i := range parts {
			avail[i] = len(parts[i])
		}
		shares := shareCap(avail, graph.TraceSuggestions)
		out := TraceCallPathOutput{Chains: [][]TraceHop{}, RepoSuggestions: []RepoSuggestion{}, Hint: noSymbolHint(in.Symbol, servedLabels(rs)), Notes: replyNotes(rs, nil, nil)}
		mapped := make([][]RepoSuggestion, len(parts))
		for i, suggestions := range parts {
			rows := make([]RepoSuggestion, 0, min(len(suggestions), shares[i]))
			for _, name := range suggestions[:min(len(suggestions), shares[i])] {
				rows = append(rows, RepoSuggestion{Repo: rs[i].label, Symbol: name})
			}
			mapped[i] = rows
		}
		out.RepoSuggestions = appendInTurn(out.RepoSuggestions, mapped, graph.TraceSuggestions)
		return out, nil
	}
}

func findReferencesServed(ctx context.Context, a *app.App, in FindReferencesInput) (FindReferencesOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return FindReferencesOutput{}, err
	}
	name := graph.ReferenceName(in.Symbol)
	var found []repoState
	for _, s := range rs {
		if s.empty {
			continue
		}
		has, err := s.rc.Graph.HasSymbol(ctx, s.rc.Git.Worktree, "", name)
		if err != nil {
			return FindReferencesOutput{}, fmt.Errorf("%s: %w", s.label, err)
		}
		if has {
			found = append(found, s)
		}
	}
	if len(found) > 1 {
		return FindReferencesOutput{Resolved: true, References: []ReferenceOut{}, Repos: repoNames(found), Hint: severalReposHint(in.Symbol, found), Notes: replyNotes(rs, nil, nil)}, nil
	}
	switch len(found) {
	case 1:
		owner := found[0]
		out, err := referencesIn(ctx, owner.rc, in, owner.hint())
		if err != nil {
			return FindReferencesOutput{}, err
		}
		out.Repo, out.Notes = owner.label, replyNotes(rs, map[*app.RepoContext]bool{owner.rc: true}, nil)
		return out, nil
	default:
		limit := effectiveLimit(in.Limit, graph.DefaultListLimit)
		parts := make([][]graph.Reference, len(rs))
		metas := make([]graph.ReferencesMeta, len(rs))
		avail := make([]int, len(rs))
		for i, s := range rs {
			parts[i], metas[i], err = s.rc.Graph.TextReferences(ctx, s.rc.Git.Worktree, in.Symbol, limit, s.empty)
			if err != nil {
				return FindReferencesOutput{}, fmt.Errorf("%s: %w", s.label, err)
			}
			avail[i] = len(parts[i])
		}
		shares := shareCap(avail, limit)
		out := FindReferencesOutput{References: []ReferenceOut{}, Notes: replyNotes(rs, nil, nil)}
		truncated := false
		mapped := make([][]ReferenceOut, len(parts))
		for i, refs := range parts {
			truncated = truncated || metas[i].Truncated
			rows := make([]ReferenceOut, 0, min(len(refs), shares[i]))
			for _, r := range refs[:min(len(refs), shares[i])] {
				rows = append(rows, ReferenceOut{Repo: rs[i].label, Path: r.Path, Line: r.Line, Kind: r.Kind, From: r.From, Text: r.Text, IsTest: r.IsTest, Match: r.Match})
			}
			mapped[i] = rows
		}
		out.References = appendInTurn(out.References, mapped, limit)
		out.Count, out.Resolved = len(out.References), false
		out.Truncated = truncated || sumInts(avail) > out.Count
		if out.Truncated {
			out.Hint = sharedCapHint(a)
		}
		return out, nil
	}
}

func getFileOutlineServed(ctx context.Context, a *app.App, in GetFileOutlineInput) (GetFileOutlineOutput, error) {
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return GetFileOutlineOutput{}, err
	}
	owned := app.OwnedFiles(a.Repos, in.File)
	switch len(owned) {
	case 0:
		return GetFileOutlineOutput{Symbols: []OutlineSym{}, Hint: noFileHint(in.File, servedLabels(rs)), Notes: replyNotes(rs, nil, nil)}, nil
	case 1:
		owner := stateFor(rs, owned[0].Repo)
		var out GetFileOutlineOutput
		if owner.empty {
			out = outlineOut(nil, "")
		} else {
			out, err = outlineIn(ctx, owner.rc, owned[0].Rel, owner.hint())
			if err != nil {
				return GetFileOutlineOutput{}, err
			}
		}
		out.Repo, out.Notes = owner.label, replyNotes(rs, map[*app.RepoContext]bool{owner.rc: true}, nil)
		return out, nil
	default:
		files := fileCandidates(a, owned)
		return GetFileOutlineOutput{Symbols: []OutlineSym{}, Files: files, Hint: fmt.Sprintf("%s names %d files in the served repos. Call again with a listed file's repo as repo and its path as file.", in.File, len(files)), Notes: replyNotes(rs, nil, nil)}, nil
	}
}

func repoNames(rs []repoState) []string {
	names := make([]string, len(rs))
	for i, s := range rs {
		names[i] = s.label
	}
	return names
}

func fileCandidates(a *app.App, files []app.OwnedFile) []FileCandidate {
	out := make([]FileCandidate, len(files))
	for i, f := range files {
		out[i] = FileCandidate{Repo: repoLabel(a, f.Repo), Path: f.Rel}
	}
	return out
}

type snippetSettle struct {
	owner    *repoState
	file     string
	repos    []repoState
	files    []app.OwnedFile
	searched []repoState
}

func settleSnippet(ctx context.Context, rs []repoState, fileGiven bool, owned []app.OwnedFile, symbol string) (snippetSettle, error) {
	if fileGiven {
		switch len(owned) {
		case 0:
			return snippetSettle{searched: rs}, nil
		case 1:
			s := stateForPtr(rs, owned[0].Repo)
			return snippetSettle{owner: s, file: owned[0].Rel}, nil
		default:
			var candidates []app.OwnedFile
			for _, f := range owned {
				s := stateFor(rs, f.Repo)
				if s.empty {
					continue
				}
				has, err := f.Repo.Graph.HasSymbol(ctx, f.Repo.Git.Worktree, f.Rel, symbol)
				if err != nil {
					return snippetSettle{}, fmt.Errorf("%s: %w", s.label, err)
				}
				if has {
					candidates = append(candidates, f)
				}
			}
			switch len(candidates) {
			case 1:
				return snippetSettle{owner: stateForPtr(rs, candidates[0].Repo), file: candidates[0].Rel}, nil
			case 0:
				var searched []repoState
				seen := map[*app.RepoContext]bool{}
				for _, f := range owned {
					if !seen[f.Repo] {
						searched = append(searched, stateFor(rs, f.Repo))
						seen[f.Repo] = true
					}
				}
				return snippetSettle{searched: searched}, nil
			default:
				return snippetSettle{files: candidates}, nil
			}
		}
	}
	var found []repoState
	for i := range rs {
		if rs[i].empty {
			continue
		}
		has, err := rs[i].rc.Graph.HasSymbol(ctx, rs[i].rc.Git.Worktree, "", symbol)
		if err != nil {
			return snippetSettle{}, fmt.Errorf("%s: %w", rs[i].label, err)
		}
		if has {
			found = append(found, rs[i])
		}
	}
	switch len(found) {
	case 0:
		return snippetSettle{searched: rs}, nil
	case 1:
		return snippetSettle{owner: stateForPtr(rs, found[0].rc)}, nil
	default:
		return snippetSettle{repos: found}, nil
	}
}

func getCodeSnippetServed(ctx context.Context, a *app.App, in GetCodeSnippetInput) (GetCodeSnippetOutput, error) {
	if len(in.Symbols) == 0 && in.Symbol == "" {
		return GetCodeSnippetOutput{}, fmt.Errorf("pass symbol (one) or symbols (batch)")
	}
	rs, err := freshenServed(ctx, a)
	if err != nil {
		return GetCodeSnippetOutput{}, err
	}
	var owned []app.OwnedFile
	if in.File != "" {
		owned = app.OwnedFiles(a.Repos, in.File)
	}
	if len(in.Symbols) == 0 {
		settled, err := settleSnippet(ctx, rs, in.File != "", owned, in.Symbol)
		if err != nil {
			return GetCodeSnippetOutput{}, err
		}
		if settled.owner != nil {
			return settledSnippet(ctx, rs, *settled.owner, settled.file, in.Symbol)
		}
		out := GetCodeSnippetOutput{Found: false, Notes: replyNotes(rs, nil, nil)}
		if len(settled.repos) > 0 {
			out.Repos = repoNames(settled.repos)
			out.Hint = severalReposHint(in.Symbol, settled.repos)
		} else if len(settled.files) > 0 {
			out.Files = fileCandidates(a, settled.files)
			out.Hint = fmt.Sprintf("%s is in several files named %s. Call again with a listed file's repo as repo and its path as file.", in.Symbol, in.File)
		} else {
			searched := settled.searched
			if in.File != "" && len(owned) == 0 {
				out.Hint = noFileHint(in.File, servedLabels(rs))
			} else {
				out.Hint = noSymbolHint(in.Symbol, labelsForStates(searched))
			}
		}
		return out, nil
	}
	return getCodeSnippetBatchServed(ctx, a, rs, in, owned)
}

func settledSnippet(ctx context.Context, rs []repoState, owner repoState, file, symbol string) (GetCodeSnippetOutput, error) {
	out := GetCodeSnippetOutput{Found: false}
	if !owner.empty {
		var err error
		out, err = snippetForSymbol(ctx, owner.rc, file, symbol)
		if err != nil {
			return GetCodeSnippetOutput{}, err
		}
	}
	out.Repo, out.Hint = owner.label, owner.hint()
	out.Notes = replyNotes(rs, map[*app.RepoContext]bool{owner.rc: true}, nil)
	return out, nil
}

func getCodeSnippetBatchServed(ctx context.Context, a *app.App, rs []repoState, in GetCodeSnippetInput, owned []app.OwnedFile) (GetCodeSnippetOutput, error) {
	batch := in.Symbols
	if len(batch) > maxBatchSnippets {
		batch = batch[:maxBatchSnippets]
	}
	if in.File != "" && len(owned) == 1 {
		owner := stateFor(rs, owned[0].Repo)
		out := GetCodeSnippetOutput{Snippets: []BatchSnippet{}}
		if len(in.Symbols) > maxBatchSnippets {
			out.Skipped = in.Symbols[maxBatchSnippets:]
		}
		if owner.empty {
			for _, symbol := range batch {
				out.Snippets = append(out.Snippets, BatchSnippet{Symbol: symbol, Found: false, Repo: owner.label})
			}
		} else {
			var err error
			out, err = getCodeSnippetIn(ctx, owner.rc, GetCodeSnippetInput{File: owned[0].Rel, Symbols: in.Symbols}, owner.hint())
			if err != nil {
				return GetCodeSnippetOutput{}, err
			}
			for i := range out.Snippets {
				out.Snippets[i].Repo = owner.label
			}
		}
		out.Repo, out.Notes = owner.label, replyNotes(rs, map[*app.RepoContext]bool{owner.rc: true}, nil)
		return out, nil
	}
	out := GetCodeSnippetOutput{Snippets: []BatchSnippet{}}
	if len(in.Symbols) > maxBatchSnippets {
		out.Skipped = in.Symbols[maxBatchSnippets:]
	}
	answered := map[*app.RepoContext]bool{}
	answeredHint := map[*app.RepoContext]bool{}
	var (
		severalRepos, severalFiles bool
		notFound                   []string
		searched                   []repoState
	)
	for _, symbol := range batch {
		settled, err := settleSnippet(ctx, rs, in.File != "", owned, symbol)
		if err != nil {
			return GetCodeSnippetOutput{}, err
		}
		entry := BatchSnippet{Symbol: symbol, Found: false}
		switch {
		case settled.owner != nil:
			one := GetCodeSnippetOutput{Found: false}
			if !settled.owner.empty {
				one, err = snippetForSymbol(ctx, settled.owner.rc, settled.file, symbol)
				if err != nil {
					return GetCodeSnippetOutput{}, err
				}
			}
			entry.Found, entry.Path, entry.StartLine, entry.EndLine = one.Found, one.Path, one.StartLine, one.EndLine
			entry.QualifiedName, entry.Snippet, entry.Candidates = one.QualifiedName, one.Snippet, one.Candidates
			entry.Repo, entry.Truncated, entry.usage = settled.owner.label, one.Truncated, one.usage
			answered[settled.owner.rc] = true
			if h := settled.owner.hint(); h != "" && !answeredHint[settled.owner.rc] {
				entry.Hint = h
				answeredHint[settled.owner.rc] = true
			}
		case len(settled.repos) > 0:
			entry.Repos = repoNames(settled.repos)
			severalRepos = true
		case len(settled.files) > 0:
			entry.Files = fileCandidates(a, settled.files)
			severalFiles = true
		default:
			notFound = append(notFound, symbol)
			searched = settled.searched
		}
		out.Snippets = append(out.Snippets, entry)
	}
	out.Notes = replyNotes(rs, answered, nil)
	var hints []string
	if severalRepos {
		hints = append(hints, "For a symbol listed with repos, call again with one of them as repo and only those symbols.")
	}
	if severalFiles {
		hints = append(hints, "For a symbol listed with files, call again with that file's repo as repo and its path as file.")
	}
	if in.File != "" && len(owned) == 0 {
		hints = append(hints, noFileHint(in.File, servedLabels(rs)))
	} else if len(notFound) > 0 {
		hints = append(hints, noSymbolHint(strings.Join(notFound, " or "), labelsForStates(searched)))
	}
	out.Hint = strings.Join(hints, " ")
	return out, nil
}

func labelsForStates(rs []repoState) string {
	labels := make([]string, len(rs))
	for i, s := range rs {
		labels[i] = s.label
	}
	return strings.Join(labels, ", ")
}
