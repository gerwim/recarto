package app

import (
	"context"
	"sort"
	"strings"

	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/memory"
)

// MemoryTarget identifies one memory store served by ID-taking operations.
type MemoryTarget struct {
	Engine    *memory.Engine
	Repo      *RepoContext // non-nil for repo stores; nil for workspace
	Workspace bool
}

// MemoryTargets returns every store served by a in deterministic order:
// a.AllRepos() followed by a.Workspace (when non-nil).
func (a *App) MemoryTargets() []MemoryTarget {
	repos := a.AllRepos()
	targets := make([]MemoryTarget, 0, len(repos)+1)
	for _, rc := range repos {
		if rc != nil && rc.Engine != nil {
			targets = append(targets, MemoryTarget{Engine: rc.Engine, Repo: rc})
		}
	}
	if a.Workspace != nil && a.Workspace.Engine != nil {
		targets = append(targets, MemoryTarget{Engine: a.Workspace.Engine, Workspace: true})
	}
	return targets
}

// ResolvedMemory pairs a uniquely resolved full memory ID with the store holding it.
type ResolvedMemory struct {
	ID     string
	Target MemoryTarget
}

// ResolveMemoryID resolves raw across ALL targets without short-circuiting on the
// first short-ID hit, so cross-store ambiguity is always detected.
func ResolveMemoryID(ctx context.Context, targets []MemoryTarget, raw string) (ResolvedMemory, bool, error) {
	unwrapped := ids.Unwrap(raw)
	if unwrapped == "" {
		return ResolvedMemory{}, false, nil
	}

	var hits []ResolvedMemory
	for _, t := range targets {
		if t.Engine == nil {
			continue
		}
		matches, err := t.Engine.ResolveIDMatches(ctx, raw)
		if err != nil {
			return ResolvedMemory{}, false, err
		}
		for _, m := range matches {
			if strings.EqualFold(m, unwrapped) {
				return ResolvedMemory{ID: m, Target: t}, true, nil
			}
			hits = append(hits, ResolvedMemory{ID: m, Target: t})
		}
	}

	switch len(hits) {
	case 0:
		return ResolvedMemory{}, false, nil
	case 1:
		return hits[0], true, nil
	default:
		seen := make(map[string]bool, len(hits))
		uniq := make([]string, 0, len(hits))
		for _, h := range hits {
			if !seen[h.ID] {
				seen[h.ID] = true
				uniq = append(uniq, h.ID)
			}
		}
		sort.Strings(uniq)
		return ResolvedMemory{}, false, &memory.AmbiguousIDError{Input: unwrapped, Matches: uniq}
	}
}
