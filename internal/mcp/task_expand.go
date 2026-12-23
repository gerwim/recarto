package mcp

import (
	"context"
	"slices"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/retrieval"
)

type expansion uint8

const (
	locationsOnly expansion = iota
	outgoingCalls
	callsOrMembers
)

// Each candidate indexes exactly one scoped location. Keep the two slices
// aligned so the selector never needs to know about MCP or repository state.
type passagePool struct {
	matches []taskMatch
	sources []retrieval.Candidate
	spent   int
	partial bool
}

func (p *passagePool) add(m taskMatch, origin retrieval.Origin) int {
	p.matches = append(p.matches, m)
	p.sources = append(p.sources, retrieval.Candidate{Origin: origin, Name: m.hit.Name})
	return len(p.sources) - 1
}

func passageSeeds(matches []taskMatch) passagePool {
	var pool passagePool
	if len(matches) == 0 {
		return pool
	}
	lead := matches[0]
	process := lead.source == rankedTask && lead.hit.BehaviorMatch()
	for _, m := range matches {
		if process && graph.ValueTier(m.hit) != 0 {
			// A container can repeat every term in the underlying
			// declarations. Preserve the search priority in the selector.
			pool.partial = true
			continue
		}
		origin := retrieval.Ranked
		if m.source == namedTask {
			origin = retrieval.Subject
		}
		i := pool.add(m, origin)
		if !process || lead.repo.rc != m.repo.rc || m.source != rankedTask {
			continue
		}
		// The leader and complementary operations remain independent
		// ranked matches. Only an observed call can connect their bodies.
		c := &pool.sources[i]
		if i == 0 || m.hit.Complements(lead.hit) {
			c.Origin = retrieval.Operation
		}
		if i == 0 || graph.IsTypeKind(m.hit.Kind) || graph.IsTypeKind(lead.hit.Kind) {
			continue
		}
		c.ToLead = m.hit.CallSitesTo(lead.hit)
		c.FromLead = lead.hit.CallSitesTo(m.hit)
	}
	return pool
}

// Follow one step only for a named behavior with an outstanding question.
// Never change repository, use memory to expand scope, or expand a file
// restriction, an ambiguous subject, or an exact definition lookup.
func (p *passagePool) expand(ctx context.Context, mode expansion, clues graph.TaskHints, residual string) {
	if mode == locationsOnly || residual == "" || len(p.matches) != 1 || p.sources[0].Origin != retrieval.Subject ||
		clues.Definition || len(clues.Files) > 0 {
		return
	}
	root := p.matches[0]
	if root.repo.fresh.State != graph.Fresh {
		p.partial = true
		return
	}
	rc, hit := root.repo.rc, root.hit
	if graph.IsTypeKind(hit.Kind) || hit.Ref() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	wt := rc.Git.Worktree
	sites, more, err := rc.Graph.CalleeSites(ctx, wt, hit, 8)
	p.partial = more || err != nil
	seen := map[string]int{hit.Ref(): 0}
	for _, s := range sites {
		if len(s.Targets) != 1 {
			// Don't let an unresolved choice of platform or overload turn
			// into a confident answer through the member fallback.
			p.partial = true
			continue
		}
		target := s.Targets[0]
		h := target.Definition
		if h.Ref() == "" || h.IsTest() || graph.IsTypeKind(h.Kind) {
			continue
		}
		i, found := seen[h.Ref()]
		if !found {
			i = p.add(taskMatch{repo: root.repo, hit: h}, retrieval.Callee)
			seen[h.Ref()] = i
		}
		if i != 0 {
			c := &p.sources[i]
			c.FromLead = append(c.FromLead, retrieval.Call{Line: s.Line, StartByte: s.StartByte, Confidence: target.Confidence})
		}
	}
	if mode != callsOrMembers || len(sites) != 0 || p.partial || hit.Name == hit.QualifiedName {
		return
	}
	peers, more, err := rc.Graph.RelatedMembers(ctx, wt, hit, residual, 5)
	p.partial = more || err != nil
	for _, h := range peers {
		p.add(taskMatch{repo: root.repo, hit: h}, retrieval.Member)
	}
}

func (p *passagePool) read(ctx context.Context) error {
	// Bound optional syntax work for the whole page, across stores. An
	// exhausted internal budget leaves locations usable. Caller cancellation
	// must still stop the entire request.
	scan, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()

	var repos []*app.RepoContext
	for _, m := range p.matches {
		// A matching hash alone cannot tell us whether the path is
		// still included after an ignore-rule or checkout change.
		if m.repo.fresh.State != graph.Fresh {
			p.partial = true
			continue
		}
		rc := m.repo.rc
		if !slices.Contains(repos, rc) {
			repos = append(repos, rc)
		}
	}
	for _, rc := range repos {
		var hits []graph.SearchResult
		for _, m := range p.matches {
			if m.repo.rc == rc {
				hits = append(hits, m.hit)
			}
		}
		defs, spent, err := rc.Graph.ReadEvidence(scan, rc.Git.Worktree, hits, graph.MaxEvidenceBytes-p.spent)
		if scan.Err() != nil {
			p.partial = true
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		p.spent += spent
		for i, m := range p.matches {
			if m.repo.rc == rc {
				p.sources[i].Definition = defs[m.hit.Ref()]
			}
		}
	}
	return ctx.Err()
}

// memorySubjects decouples recall from the ranked shortlist. Include all
// requested subjects before any display cut, plus verified code the caller
// will actually receive. An incidental file match never grants that scope.
func (p passagePool) memorySubjects(initial []taskMatch, selected []retrieval.Passage) []taskMatch {
	var scope []taskMatch
	for _, m := range initial {
		if m.source == namedTask && !m.ambiguous {
			scope = append(scope, m)
		}
	}
	for _, piece := range selected {
		m := p.matches[piece.Index]
		if m.source != namedTask {
			scope = append(scope, m)
		}
	}
	return scope
}
