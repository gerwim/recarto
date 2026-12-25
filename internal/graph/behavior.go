package graph

import (
	"cmp"
	"math/bits"
	"path"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
)

// A process can be split across several operations. Retain the query
// words supported by each source separately. Only direct lexical support
// may recruit another symbol, independent of the embedding model.
type topicWords uint16

func (m topicWords) count() int { return bits.OnesCount16(uint16(m)) }

// Source scans need only a bit per term to record direct matches.
// Keep the full scores only when semantic ranking needs them.
func (r *conceptRanker) wordCoverage(word string) topicWords {
	if matched, ok := r.lexical[word]; ok {
		return matched
	}
	scores := r.word(word)
	var matched topicWords
	for i, s := range scores[:len(r.words)] {
		if s >= .75 {
			matched |= 1 << i
		}
	}
	if r.lexical != nil {
		r.lexical[word] = matched
	}
	return matched
}

func (r *conceptRanker) matching(words []string) topicWords {
	matched, _ := r.coverage(words)
	return matched
}

// One identifier word can match several spellings in a question
// ("frame" and "frames"). Track support for every word in the
// identifier separately from the number of question terms matched.
func (r *conceptRanker) coverage(words []string) (topicWords, bool) {
	var matched topicWords
	all := len(words) > 0
	for _, word := range words {
		current := r.wordCoverage(word)
		all = all && current != 0
		matched |= current
	}
	return matched, all
}

type behaviorEvidence struct {
	node             *overviewNode
	ownerSupport     int         // consecutive query words in the receiver
	nameSupport      float64     // matched name or fraction of consecutive query pairs in it
	name, scope, doc topicWords  // name, name with containing scope, attached comment
	expression       topicWords  // additional terms in a verified single-statement body
	definition       *conceptHit // unique implementation of this logical symbol
	bodySignal       int         // preference among peers matching the same subject and action
	via              topicWords  // additional evidence from resolved calls
	coherence        float64     // fraction of the question covered by those calls
	support          float64     // test support relative to other callers covering the same words
	called           []string    // supported query terms
	near             []string    // actual callee names for the semantic reranker
}

// A sequence in the declared name is stronger evidence than the same
// words scattered through documentation. A single word earns no
// additional credit. Keep only the longest contiguous shared sequence.
func (r *conceptRanker) phrase(words []string) float64 {
	return float64(max(0, r.longestRun(words, 0)-1)) / float64(max(1, len(r.words)-1))
}

func (r *conceptRanker) longestRun(words []string, skip topicWords) int {
	var runs [maxConceptTerms]int
	best := 0
	for _, word := range words {
		if graphFiller(word) {
			continue
		}
		current := r.wordCoverage(word) &^ skip
		// Traverse backwards to extend only runs ending on the previous word.
		for j := len(r.words) - 1; j >= 0; j-- {
			if current&(1<<j) == 0 {
				runs[j] = 0
				continue
			}
			runs[j] = 1
			if j > 0 {
				runs[j] += runs[j-1]
			}
			best = max(best, runs[j])
		}
	}
	return best
}

func (r *conceptRanker) describe(h *conceptHit) *behaviorEvidence {
	b := &behaviorEvidence{}
	s := h.result
	words := searchWords(s.Name, 24)
	var fullName bool
	b.name, fullName = r.coverage(words)
	if fullName {
		b.nameSupport = 1
	} else if b.name.count() > 1 {
		b.nameSupport = r.phrase(words)
	}
	b.scope = b.name | r.matching(strings.Fields(h.location))
	if i := lastDot(s.QualifiedName); i >= 0 {
		owner := s.QualifiedName[:i]
		b.scope |= r.matching(searchWords(owner, 24))
		// A shared action (read, write, ...) can occur on many
		// receivers. Require a separate phrase in the receiver and
		// a matching implementation before crediting its specificity.
		if s.Kind == "method" && s.form == parse.BodyCompound && fullName {
			receiver := searchWords(owner[lastDot(owner)+1:], 24)
			if n := r.longestRun(receiver, b.name); n >= 2 {
				b.ownerSupport = min(n, 3) // bounded by the strongest coordinator
			}
		}
	}
	b.doc = r.matching(strings.Fields(h.documentation))
	match := topicInPath
	if b.name != 0 {
		match = topicInName
	} else if b.scope.count() >= 2 {
		match = topicInScope
	}
	b.node = newOverviewNode(s, match)
	return b
}

// Only a caller that connects distinct relevant operations can earn
// credit for terms found in other definitions. Same-file calls can be
// resolved locally. Across files require a high-confidence resolution.
func (index behaviorIndex) corroborate(hits []conceptHit, words []string) {
	peak := make(map[topicWords]float64)
	byID := make(map[string]*conceptHit, len(hits))
	for i := range hits {
		if id := hits[i].result.NodeID; id != "" {
			byID[id] = &hits[i]
		}
	}
	for i := range hits {
		h := &hits[i]
		if b := h.behavior; b != nil && b.node.operation() {
			if impl := index.implementation(b); impl != nil {
				impl.bodySignal = 1
			}
			if delegate := index.sameSymbolDelegate(b, byID); delegate != nil && b.definition == nil {
				b.definition = delegate
			}
			if score, ok := b.coordinator(index, words); ok {
				h.result.Score = max(h.result.Score, score)
				peak[b.via] = max(peak[b.via], b.support)
			}
		}
	}
	for i := range hits {
		if b := hits[i].behavior; b != nil && b.support > 0 {
			b.support /= peak[b.via]
		}
	}
}

func (b *behaviorEvidence) coordinator(index behaviorIndex, words []string) (float64, bool) {
	// Require independent support for the caller as well.
	if b.name == 0 && b.scope.count() < 2 {
		return 0, false
	}
	var covered topicWords
	var links int
	var sum float64
	for _, site := range b.node.calls {
		to := index[site.target]
		if to == nil || !to.node.operation() || to.scope == 0 {
			continue
		}
		if site.confidence < .8 && to.node.result.Path != b.node.result.Path {
			continue
		}
		covered |= to.scope
		if len(b.near) < 10 {
			b.near = append(b.near, searchWords(to.node.result.Name, 6)...)
		}
		links++
		sum += to.node.result.Score
	}

	// A partial match has to add a facet beyond the caller's own
	// spelling. Repeating the same topic in helpers isn't corroboration.
	if links < 2 || covered.count()*2 <= len(words) {
		return 0, false
	}
	if b.name != 0 && covered&^b.scope == 0 && covered.count() < len(words) {
		return 0, false
	}
	b.via = covered
	b.support = float64(b.node.tests) * float64(links)
	b.coherence = float64(covered.count()) / float64(len(words))
	for j, word := range words {
		if covered&(1<<j) != 0 {
			b.called = append(b.called, word)
		}
	}
	return sum / float64(links), true
}

// A declaration can state a complete rule in its comment. Require
// corroboration of its name and coverage of two additional terms.
func (b *behaviorEvidence) rule() bool {
	return b.name.count() >= 2 && IsTypeKind(b.node.result.Kind) && (b.doc&^b.name).count() >= 2 && b.doc&b.name != 0
}

func (b *behaviorEvidence) boost(score float64) float64 {
	switch {
	case b.rule():
		score /= implementationSearch.kindWeight(b.node.result.Kind)
	case b.node.operation():
		score += 1.2 * b.coherence
		score += .4 * b.support
		score += .4 * float64(b.bodySignal+b.ownerSupport)
	default:
		return score
	}
	// A short action or phrase in the name earns credit only when
	// the scope and comment independently support the request.
	if b.scope.count() >= 2 && b.doc&^b.name != 0 {
		score += .3 * b.nameSupport
	}
	return score
}

// A second occurrence of the same words on the same path can be
// useful (for example a declaration and its main operation). Further
// repetitions have to compete against uncovered parts of the question.
type behaviorGroup struct {
	path  string
	words topicWords
}

type behaviorPage struct {
	first     *behaviorEvidence
	covered   topicWords
	seen      map[behaviorGroup]int
	connected map[string]float64
}

func (page *behaviorPage) add(b *behaviorEvidence) {
	if page.first == nil {
		page.first = b
	}
	page.seen[behaviorGroup{b.node.result.Path, b.name}]++
	page.covered |= b.scope | b.via
	if b.rule() {
		page.covered |= b.doc
	}
	if b.coherence > 0 {
		for _, site := range b.node.calls {
			page.connected[site.target] = max(page.connected[site.target], site.confidence)
		}
	}
}

// Use the same weight for one additional concept or one independent
// corroboration as the normalized lexical rank in conceptRanker.score.
func (page *behaviorPage) score(h *conceptHit) float64 {
	score, b := h.result.Score, h.behavior
	if page.first == nil || b == nil {
		return score
	}
	r, lead := h.result, page.first.node.result
	fresh := (b.scope | b.via) &^ page.covered
	confidence := page.connected[r.NodeID]
	// One isolated match in an unrelated file can introduce a
	// new word without covering a new part of the task.
	if fresh != 0 && (b.scope|b.via).count() == 1 && confidence == 0 &&
		r.Path != lead.Path && !lead.peerMethod(r) && page.first.doc&fresh == 0 {
		return score - .4
	}
	signals := fresh.count()
	if fresh&b.name != 0 {
		signals++ // direct support in the operation name
	}
	if b.via&^page.covered == 0 {
		score -= b.coherence // avoid crediting the same process twice
	}
	if confidence > 0 && b.node.operation() {
		signals++
		if confidence >= .8 && b.scope.count() >= 2 {
			signals++
		}
	} else if page.seen[behaviorGroup{r.Path, b.name}] >= 2 {
		signals--
	}
	if b.name != page.first.name {
		if (fresh&b.name != 0 || confidence > 0) && lead.peerMethod(r) {
			signals++
		}
		if r.Path == lead.Path {
			score += .2
		}
	}
	return score + .4*float64(signals)
}

// Construct the prefix greedily and retain the original score order
// on ties. The same selection runs before and after the model pass.
func coverBehavior(hits []*conceptHit) {
	page := behaviorPage{seen: make(map[behaviorGroup]int), connected: make(map[string]float64)}
	for i := range min(len(hits), questionWindow) {
		best, high := i, page.score(hits[i])
		for j := i + 1; j < len(hits) && hits[j].priority == hits[i].priority; j++ {
			if score := page.score(hits[j]); score > high {
				best, high = j, score
			}
		}
		moveHit(hits, best, i)
		if b := hits[i].behavior; b != nil {
			page.add(b)
		}
	}
}

// Shared receiver spelling is a ranking signal, never proof of a link.
func (r SearchResult) peerMethod(other SearchResult) bool {
	if r.Kind != "method" || other.Kind != "method" || r.Language != other.Language {
		return false
	}
	i, j := lastDot(r.QualifiedName), lastDot(other.QualifiedName)
	return i > 0 && i == j && r.QualifiedName[:i] == other.QualifiedName[:j]
}

// NamedStep reports a direct operation in this explanation. Require
// both a term in the operation's own name and a resolved call between
// the two symbols, in either direction.
func (r SearchResult) NamedStep(lead SearchResult) bool {
	return r.BehaviorMatch() && r.links.name != 0 && (r.callTo(lead) != nil || lead.callTo(r) != nil)
}

// Complements reports independent lexical evidence for two parts of one
// question. Require a common subject and a different contribution from
// each declaration. This establishes no call or ownership relationship.
func (r SearchResult) Complements(other SearchResult) bool {
	if !r.BehaviorMatch() || !other.BehaviorMatch() || r.links.group != other.links.group {
		return false
	}
	a, b := r.links, other.links
	if a.scope&^b.scope == 0 || b.scope&^a.scope == 0 {
		return false
	}
	return r.Path == other.Path || a.scope&b.scope != 0 ||
		r.peerMethod(other) && (a.doc&b.doc).count() >= 2 ||
		(a.scope&b.doc).count() >= 2 || (b.scope&a.doc).count() >= 2
}

// TestsForTask uses the question only to refine graph-backed tests.
// Preserve direct use and confidence first. A weak indirect path through
// common setup needs independent support in the test itself.
func (r SearchResult) TestsForTask(tests []ImpactSite) []ImpactSite {
	if !r.BehaviorMatch() || len(tests) == 0 {
		return tests
	}
	lex := newConceptRanker(conceptQuery{words: r.links.group.behaviorWords, explain: true}, nil)
	type candidate struct {
		site         ImpactSite
		terms, named int
	}
	confidence := map[string]int{"high": 2, "medium": 1}
	ranked := make([]candidate, 0, len(tests))
	for _, site := range tests {
		named := lex.matching(searchWords(site.Symbol, 40))
		n := (named | lex.matching(searchWords(path.Base(site.Path), 16))).count()
		if site.Depth > 1 && site.Confidence != "high" && n == 0 {
			continue
		}
		ranked = append(ranked, candidate{site, n, named.count()})
	}
	slices.SortStableFunc(ranked, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.site.Depth, b.site.Depth),
			cmp.Compare(confidence[b.site.Confidence], confidence[a.site.Confidence]),
			cmp.Compare(b.terms, a.terms), cmp.Compare(b.named, a.named))
	})
	out := make([]ImpactSite, len(ranked))
	for i := range ranked {
		out[i] = ranked[i].site
	}
	return out
}

// Move one result toward the beginning without changing the order of its peers.
func moveHit(hits []*conceptHit, from, to int) {
	h := hits[from]
	copy(hits[to+1:from+1], hits[to:from])
	hits[to] = h
}
