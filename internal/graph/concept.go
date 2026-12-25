package graph

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/terms"
)

// A small retrieval window bounds reranking for ordinary result pages.
// Explicitly larger requests can retrieve up to their requested limit.
const (
	maxConceptTerms = 12
	conceptWindow   = 128
)

type conceptQuery struct {
	text     string
	words    []string
	files    []string
	question bool
	explain  bool
	intent   searchIntent
	hints    TaskHints
}

func parseConcept(query string) conceptQuery {
	query = terms.Focus(query)
	q := conceptQuery{text: query, intent: intentOf(query), hints: ParseTask(query)}
	query, q.explain = q.behaviorTopic()
	words := queryWords(query, 96)
	q.question = q.explain || len(words) >= 5 || strings.Contains(query, "?")
	keep := func(w string) bool { return !graphFiller(w) && !q.intent.filler(w) }
	var filtered []string
	for _, w := range words {
		if keep(w) {
			filtered = append(filtered, w)
		}
	}
	q.words = selectConceptWords(query, filtered, keep)
	if len(q.words) == 0 && q.intent == testSearch {
		q.words = []string{"test"}
	}
	return q
}

// A multi-sentence bug report often puts 15+ words of setup before the
// actual trailing question. When the content words exceed maxConceptTerms,
// reserve up to half the budget for the trailing question sentence so its
// action and subject terms are not truncated away.
func selectConceptWords(query string, filtered []string, keep func(string) bool) []string {
	if len(filtered) <= maxConceptTerms {
		return filtered
	}
	head, tail, ok := splitTrailingQuestion(query)
	if !ok {
		return filtered[:maxConceptTerms]
	}
	var tailWords []string
	for _, w := range queryWords(tail, 48) {
		if keep(w) {
			tailWords = append(tailWords, w)
			if len(tailWords) == maxConceptTerms/2 {
				break
			}
		}
	}
	if len(tailWords) == 0 {
		return filtered[:maxConceptTerms]
	}
	var headWords []string
	for _, w := range queryWords(head, 96) {
		if keep(w) {
			headWords = append(headWords, w)
		}
	}
	out := make([]string, 0, maxConceptTerms)
	remainingTail := len(tailWords)
	for _, w := range headWords {
		if len(out)+remainingTail >= maxConceptTerms && !slices.Contains(tailWords, w) {
			continue
		}
		if len(out) == maxConceptTerms {
			break
		}
		out = append(out, w)
		if slices.Contains(tailWords, w) {
			remainingTail--
		}
	}
	for _, w := range tailWords {
		if len(out) == maxConceptTerms {
			break
		}
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

func splitTrailingQuestion(text string) (head, tail string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasSuffix(trimmed, "?") {
		return "", "", false
	}
	for i := len(trimmed) - 2; i > 0; i-- {
		switch trimmed[i] {
		case '.', '?', '!', '\n':
			if trimmed[i] == '\n' || i+1 < len(trimmed) && unicode.IsSpace(rune(trimmed[i+1])) {
				h := strings.TrimSpace(trimmed[:i+1])
				t := strings.TrimSpace(trimmed[i+1:])
				if h != "" && t != "" && processQuestion.MatchString(t) {
					return h, t, true
				}
			}
		}
	}
	return "", "", false
}

// SearchInFiles ranks definitions for an explicit task inside its named
// paths. Strip the paths first so a filename cannot make every declaration
// in the file look relevant. An empty result lets the caller fall back to
// a short outline when the request contains only a path.
func (e *Engine) SearchInFiles(ctx context.Context, worktree, task string, files []string, limit int) ([]SearchResult, error) {
	if len(files) == 0 || limit <= 0 {
		return nil, nil
	}
	task = strings.ReplaceAll(task, `\`, "/")
	for _, file := range files {
		task = strings.ReplaceAll(task, file, " ")
	}
	q := parseConcept(task)
	q.explain = false
	q.files = files
	hits, err := e.conceptSearch(ctx, worktree, q, "", "", limit)
	if err != nil {
		return nil, err
	}
	return dedupBySymbol(hits, limit), nil
}

func (e *Engine) conceptSearch(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]SearchResult, error) {
	hits, err := e.rankConcept(ctx, worktree, q, kind, lang, limit)
	if err != nil || len(hits) != 0 || kind != "" || lang != "" {
		return hits, err
	}
	if topic, ok := q.withoutSamples(); ok {
		return e.rankConcept(ctx, worktree, topic, kind, lang, limit)
	}
	return hits, nil
}

func (e *Engine) rankConcept(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]SearchResult, error) {
	if len(q.words) == 0 {
		return nil, nil
	}
	behavior := q.explain && len(q.words) >= 2 && len(q.files) == 0 && len(q.hints.Files) == 0
	// Use a single snapshot for the lexical window, members and calls.
	// Release it before encoding the question and descriptions.
	var hits []conceptHit
	var missing bool
	traceSearch(ctx, "query", q)
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		var err error
		hits, err = q.conceptHits(ctx, c, worktree, kind, lang, limit)
		traceSearch(ctx, "lexical", hits)
		if err == nil && kind == "" && lang == "" {
			missing, err = q.missingScope(ctx, c, worktree, hits)
			if err == nil && !missing {
				if refined, ok := q.withoutProseLanguage(ctx, c, worktree, hits); ok {
					q = refined
					traceSearch(ctx, "query", q)
					hits, err = q.conceptHits(ctx, c, worktree, kind, lang, limit)
					traceSearch(ctx, "lexical", hits)
				}
			}
		}
		if err != nil || missing || !behavior || len(hits) == 0 {
			return err
		}
		hits, err = expandBehavior(ctx, c, worktree, q, hits, kind, lang)
		traceSearch(ctx, "expanded", hits)
		return err
	})
	expand := kind == "" && len(q.words) >= 3 && len(q.files) == 0 && len(q.hints.Files) == 0
	if err != nil || missing || len(hits) == 0 && !(expand && (behavior || q.question)) {
		return nil, err
	}
	mode := searchMode()
	var model *embedding.Model
	if mode != lexicalOnly {
		model = embedding.Default()
	}
	ranker := newConceptRanker(q, model)
	best := 1.0
	if len(hits) != 0 {
		best = hits[0].result.Score
	}
	ranked := make([]*conceptHit, 0, len(hits))
	convincing := false
	for i := range hits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h := &hits[i]
		rank := ranker.score(h, best)
		if rank.evidence != irrelevant {
			convincing = convincing || rank.evidence == strongMatch
			h.result.Score = rank.score
			h.priority = q.intent.priority(h.result)
			ranked = append(ranked, h)
		}
	}
	// A partial match can help explain a strong one. A page made up
	// entirely of weak guesses wastes the agent's context.
	traceSearch(ctx, "eligible", ranked)
	var eligible []*conceptHit
	if !convincing {
		weak := ranked
		eligible = weak
		ranked = nil
		if expand && lang == "" && len(weak) != 0 {
			ranked, err = e.verifiedKeyReaders(ctx, worktree, q, weak)
			if err != nil {
				return nil, err
			}
		}
	}
	slices.SortStableFunc(ranked, compareConcepts)
	traceSearch(ctx, "scored", ranked)
	if behavior {
		ranked = shortlistBehavior(ranked)
		coverBehavior(ranked)
	}
	if q.question && mode == contextualSimilarity && len(ranked) > 1 {
		if err := e.rankQuestion(ctx, q, ranked); err != nil {
			return nil, err
		}
	}
	if behavior {
		coverBehavior(ranked[:min(questionWindow, len(ranked))])
	} else if kind == "" && q.openQuestion() && len(ranked) > 0 {
		if err := e.foldLocalOverloadDelegates(ctx, worktree, ranked, q.hints.Names); err != nil {
			return nil, err
		}
		ranked = dedupConceptNodeIDs(ranked)
	}
	if expand {
		traceSearch(ctx, "declarations", ranked)
		ranked, err = e.expandConcept(ctx, worktree, lang, ranker, ranked, hits, eligible, mode)
		if err != nil {
			return nil, err
		}
		if !behavior && kind == "" && q.openQuestion() && len(ranked) > 0 {
			if err := e.foldLocalOverloadDelegates(ctx, worktree, ranked, q.hints.Names); err != nil {
				return nil, err
			}
			ranked = dedupConceptNodeIDs(ranked)
		}
		q.preferOperation(ranked)
		q.preferExecutableDefinitions(ranked)
		q.preferLibrary(ranked)
	}
	if behavior {
		group := &resultGroup{behaviorWords: q.words}
		scoreByPosition(ranked)
		for _, h := range ranked {
			if b := h.behavior; b != nil {
				b.node.group = group
				b.node.name, b.node.scope, b.node.doc = b.name, b.scope|b.via, b.doc
				h.result.links = &b.node.resultLinks
			}
		}
	}
	out := make([]SearchResult, len(ranked))
	for i, h := range ranked {
		out[i] = h.result
	}
	if !behavior && kind == "" && q.question && q.hints.unscoped(q.intent) && (len(q.hints.Names) == 0 || q.hints.topicName) && len(q.files) == 0 {
		preferLocalBodies(hits, out)
	}
	traceSearch(ctx, "final", out)
	return out, nil
}
