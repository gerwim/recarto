package graph

import (
	"context"
	"os"
	"slices"
	"strings"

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
	words := searchWords(query, 96)
	q.question = q.explain || len(words) >= 5 || strings.Contains(query, "?")
	for _, w := range words {
		if graphFiller(w) || q.intent.filler(w) {
			continue
		}
		q.words = append(q.words, w)
		if len(q.words) == maxConceptTerms {
			break
		}
	}
	if len(q.words) == 0 && q.intent == testSearch {
		q.words = []string{"test"}
	}
	return q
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

func (q conceptQuery) conceptHits(ctx context.Context, c store.Conn, worktree, kind, lang string, limit int) ([]conceptHit, error) {
	return textHits(ctx, c, worktree, textQuery{
		table: "nodes_fts_stem", match: conceptMatch(q.words), describe: true, files: q.files,
	}, kind, lang, max(limit, conceptWindow))
}

func (e *Engine) conceptSearch(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]SearchResult, error) {
	if len(q.words) == 0 {
		return nil, nil
	}
	var hits []conceptHit
	var err error
	behavior := q.explain && len(q.words) >= 2 && len(q.files) == 0 && len(q.hints.Files) == 0
	if behavior {
		hits, err = e.behaviorHits(ctx, worktree, q, kind, lang, limit)
	} else {
		hits, err = q.conceptHits(ctx, e.st.DB, worktree, kind, lang, limit)
	}
	expand := kind == "" && len(q.words) >= 3 && len(q.files) == 0 && len(q.hints.Files) == 0
	if err != nil || len(hits) == 0 && !(behavior && expand) {
		return nil, err
	}
	mode := os.Getenv("RECARTO_SEMANTIC")
	var model *embedding.Model
	if mode != "0" {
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
	if !convincing {
		ranked = nil
	}
	slices.SortStableFunc(ranked, compareConcepts)
	if behavior {
		ranked = shortlistBehavior(ranked)
		coverBehavior(ranked)
	}
	if q.question && model != nil && mode != "fast" && len(ranked) > 1 {
		if err := e.rankQuestion(ctx, q, ranked); err != nil {
			return nil, err
		}
	}
	if behavior {
		coverBehavior(ranked[:min(questionWindow, len(ranked))])
	}
	if expand {
		ranked, err = e.addSourceEvidence(ctx, worktree, lang, q, ranked)
		if err != nil {
			return nil, err
		}
	}
	if behavior {
		group := &resultGroup{behaviorWords: q.words}
		for i, h := range ranked {
			h.result.Score = 1 / float64(1+i)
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
	return out, nil
}
