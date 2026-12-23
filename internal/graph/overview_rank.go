package graph

import "cmp"

func (n *overviewNode) operation() bool {
	switch n.result.Kind {
	case "function", "method", "constructor":
		return true
	}
	return false
}

// A type named after the whole topic is the strongest anchor.
// Otherwise compare named operations and owners by how broadly they
// are used. A file contributes once, even if it invokes many members.
func overviewSubject(nodes []*overviewNode) *overviewNode {
	type owner struct{ file, qualifiedName string }
	members := make(map[owner][]*overviewNode)
	for _, n := range nodes {
		r := n.result
		if i := lastDot(r.QualifiedName); i >= 0 && r.Kind == "method" {
			key := owner{r.Path, r.QualifiedName[:i]}
			members[key] = append(members[key], n)
		}
	}
	var best *overviewNode
	var bestTier, bestReach, bestDegree, bestCalls int
	for _, n := range nodes {
		r := n.result
		methods := members[owner{r.Path, r.QualifiedName}]
		var tier int
		switch {
		case n.match == topicExact && IsTypeKind(r.Kind):
			tier = 2
		case n.match == topicExact && n.operation(),
			n.match == topicInName && IsTypeKind(r.Kind) && len(methods) > 0:
			tier = 1
		default:
			continue
		}
		files := make(map[string]bool)
		for _, path := range n.usedBy {
			files[path] = true
		}
		for _, method := range methods {
			for _, path := range method.usedBy {
				files[path] = true
			}
		}
		calls := n.users + n.tests + len(n.calls)
		degree := len(methods) + calls
		if cmp.Or(cmp.Compare(tier, bestTier), cmp.Compare(len(files), bestReach),
			cmp.Compare(degree, bestDegree), cmp.Compare(calls, bestCalls)) > 0 {
			best, bestTier, bestReach = n, tier, len(files)
			bestDegree, bestCalls = degree, calls
		}
	}
	return best
}

// Each channel measures different evidence. Their scales vary greatly
// across projects, so compare them to the best observed value in this
// result set. A hundred callers can't drown out an independently tested
// operation just because this repository has few tests.
const (
	localBehavior = iota
	productionUse
	testedBehavior
	namedEntry
	directLink
	sharedMethod
	signalCount
)

type overviewEvidence [signalCount]float64

func (n *overviewNode) evidence(subject *overviewNode, shared map[string]int) overviewEvidence {
	if !n.operation() {
		return overviewEvidence{}
	}
	var v overviewEvidence
	// An operation defined alongside the subject has
	// direct local evidence even if it is seldom called externally.
	if subject != nil && n.result.Path == subject.result.Path {
		v[localBehavior] = float64(1 + len(n.calls))
		if n.result.Kind == "method" {
			v[sharedMethod] = float64(shared[n.key])
		}
	}
	if n.match >= topicInScope {
		v[productionUse] = float64(n.users)
	}
	// Count paths through this operation. A directly tested leaf still
	// provides a behavior example even without outbound calls.
	v[testedBehavior] = float64(n.tests) * float64(max(1, len(n.calls)))
	if n.match >= topicInName {
		v[namedEntry] = float64(n.users+1) * float64(len(n.calls))
	}
	return v
}

// When a type has multiple definitions, methods common to these files
// help explain the selected type. This is a ranking signal only. Never
// attribute an ambiguous call to a particular implementation.
func sharedMethods(nodes []*overviewNode, subject *overviewNode) map[string]int {
	if subject == nil || !IsTypeKind(subject.result.Kind) {
		return nil
	}
	type entry struct{ key, path string }
	seen := make(map[entry]bool)
	out := make(map[string]int)
	s := subject.result
	for _, n := range nodes {
		r := n.result
		if r.Kind != "method" || r.Language != s.Language || r.Path == s.Path {
			continue
		}
		i := lastDot(r.QualifiedName)
		if i < 1 || r.QualifiedName[:i] != s.QualifiedName {
			continue
		}
		k := entry{n.key, r.Path}
		if !seen[k] {
			out[n.key]++
			seen[k] = true
		}
	}
	return out
}

// A fact is either a declaration or a direct call with both endpoints.
// The latter can bring in an otherwise unnamed coordinator, but never
// without the evidence connecting it to the topic.
type overviewFact struct {
	first, second *overviewNode
	value         overviewEvidence
}

func overviewFacts(nodes []*overviewNode, subject *overviewNode) []overviewFact {
	shared := sharedMethods(nodes, subject)
	index := make(map[string]*overviewNode, len(nodes))
	facts := make([]overviewFact, 0, len(nodes))
	for _, n := range nodes {
		index[n.result.NodeID] = n
		if n.match != topicByCall {
			facts = append(facts, overviewFact{first: n, value: n.evidence(subject, shared)})
		}
	}
	for _, from := range nodes {
		if !from.operation() || len(from.calls) < 2 {
			continue
		}
		// Sites are in lexical rank order, independent of map iteration.
		for _, site := range from.calls {
			to := index[site.target]
			if to.match < topicInScope || !to.operation() || to.key == from.key {
				continue
			}
			value := from.evidence(subject, shared).union(to.evidence(subject, shared))
			value[directLink] = site.confidence * float64(1+from.users) * float64(to.users)
			facts = append(facts, overviewFact{first: to, second: from, value: value})
		}
	}
	return facts
}

func (v overviewEvidence) union(other overviewEvidence) overviewEvidence {
	for i := range v {
		v[i] = max(v[i], other[i])
	}
	return v
}

// Only pay for evidence beyond what is already visible. A connection
// covers two symbols and is normalized to the same value per endpoint.
func (v overviewEvidence) gain(covered, peak overviewEvidence) float64 {
	var total float64
	for i, value := range v {
		if value > covered[i] {
			gain := (value - covered[i]) / peak[i]
			if i == directLink {
				gain *= 2
			}
			total += gain
		}
	}
	return total
}

// Count new symbols. A different overload cannot stand in for the
// endpoint of a resolved call, even if its display name is identical.
func (f overviewFact) cost(chosen map[string]*overviewNode) int {
	cost := 0
	for _, n := range [...]*overviewNode{f.first, f.second} {
		if n == nil {
			continue
		}
		if prev := chosen[n.key]; prev == nil {
			cost++
		} else if prev != n {
			return 0
		}
	}
	return cost
}

// Start with the subject, then greedily maximize marginal evidence
// per new symbol. Select whole facts before truncating to preserve the
// same ranking for all page sizes, including a cut in the middle of a pair.
func selectOverview(nodes []*overviewNode, limit int) []SearchResult {
	if len(nodes) == 0 || limit <= 0 {
		return nil
	}
	subject := overviewSubject(nodes)
	facts := overviewFacts(nodes, subject)
	var peak, covered overviewEvidence
	for _, f := range facts {
		peak = peak.union(f.value)
	}

	chosen := make(map[string]*overviewNode)
	paths := make(map[string]bool)
	out := make([]SearchResult, 0, min(len(nodes), limit))
	group := &resultGroup{}
	add := func(n *overviewNode) {
		if n == nil || chosen[n.key] != nil || len(out) >= limit {
			return
		}
		chosen[n.key] = n
		r := n.result
		paths[r.Path] = true
		r.Score = 1 / float64(1+len(out))
		n.group = group
		r.links = &n.resultLinks
		out = append(out, r)
	}
	if subject != nil {
		add(subject)
		covered = subject.evidence(subject, nil)
	}
	for len(out) < limit {
		var best overviewFact
		var high float64
		for _, f := range facts {
			gain := f.value.gain(covered, peak)
			if gain <= high {
				continue
			}
			if cost := f.cost(chosen); cost > 0 && gain/float64(cost) > high {
				high, best = gain/float64(cost), f
			}
		}
		if high == 0 {
			break
		}
		add(best.first)
		add(best.second)
		covered = covered.union(best.value)
	}

	// Once the evidence is exhausted, prefer distinct source files
	// before filling the rest in lexical order. Call-only candidates
	// have no standalone relevance.
	for _, n := range nodes {
		if len(out) == limit {
			return out
		}
		if n.match >= topicInName && !paths[n.result.Path] {
			add(n)
		}
	}
	for _, n := range nodes {
		if len(out) == limit {
			break
		}
		if n.match != topicByCall {
			add(n)
		}
	}
	return out
}
