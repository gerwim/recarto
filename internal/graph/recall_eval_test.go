//go:build retrieval_eval

package graph

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/store/storetest"
)

// TestRecallArms runs in a pinned worktree. Only questions cross the
// process boundary. Compare raw graph candidates before MCP presentation.
// Neither the experiment nor any query log is in the release build.
func TestRecallArms(t *testing.T) {
	uri := os.Getenv("RECARTO_EVAL_STORE")
	if uri == "" {
		t.Skip("run via the Linux candidate comparison")
	}
	db, err := sql.Open("sqlite", uri+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, db)
	st := &store.Store{DB: db}
	e, err := New(st, ledger.New(st), clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	wt, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var cases []string
	if err := json.NewDecoder(os.Stdin).Decode(&cases); err != nil {
		t.Fatal(err)
	}
	for i, question := range cases {
		arms := make(map[string]recallArm)
		order := []bool{false, true}
		if i%2 > 0 {
			slices.Reverse(order)
		}
		for _, current := range order {
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			q := parseConcept(question)
			save := func(name string, hits []conceptHit) {
				if ctx.Err() == nil {
					arms[name] = recallArm{IDs: recallIDs(hits), Micros: time.Since(start).Microseconds()}
				}
			}
			if current {
				var ranked []SearchResult
				ranked, err = e.conceptSearch(ctx, wt, q, "", "", questionPage+1)
				var pool []conceptHit
				seen := map[string]bool{}
				for _, r := range ranked {
					if !r.IsTest() && !seen[r.NodeID] {
						pool = append(pool, conceptHit{result: r})
						seen[r.NodeID] = true
					}
					if len(pool) == 20 {
						break
					}
				}
				save("current", pool)
				if err == nil && ctx.Err() == nil {
					err = e.compareOrdering(ctx, wt, pool, save)
				}
			} else {
				err = e.compareRecall(ctx, wt, q, save)
			}
			cancel()
			if err != nil && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		}
		data, err := json.Marshal(arms)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("RECALL\t%s\n", data)
	}
}

type recallArm struct {
	IDs    []string
	Micros int64
}

// Test paths are excluded consistently across the production-code
// windows. Keep at most twenty distinct declarations at the output.
func recallIDs(hits []conceptHit) []string {
	var ids []string
	for _, h := range hits {
		if !h.result.IsTest() && !slices.Contains(ids, h.result.NodeID) {
			ids = append(ids, h.result.NodeID)
			if len(ids) == 20 {
				break
			}
		}
	}
	return ids
}

// Keep the first two positions and vary just one preference at a time
// among the remaining eighteen positions. No new nodes enter this pool.
func (e *Engine) compareOrdering(ctx context.Context, wt string, pool []conceptHit, save func(string, []conceptHit)) error {
	var seeds []*conceptHit
	for i := range pool[:min(2, len(pool))] {
		seeds = append(seeds, &pool[i])
	}
	callers, callees := map[string]bool{}, map[string]bool{}
	if len(pool) > questionPage {
		ops, err := e.localOperations(ctx, wt, seeds)
		if err != nil {
			return err
		}
		for _, op := range ops {
			// op.callers are seeds that call op, and conversely.
			callers[op.result.NodeID] = op.callees != 0
			callees[op.result.NodeID] = op.callers != 0
		}
	}
	prefer := func(name string, favored func(SearchResult) bool) {
		sorted := slices.Clone(pool)
		slices.SortStableFunc(sorted[len(seeds):], func(a, b conceptHit) int {
			x, y := favored(a.result), favored(b.result)
			if x == y {
				return 0
			}
			if x {
				return -1
			}
			return 1
		})
		save(name, sorted)
	}
	prefer("callers", func(r SearchResult) bool { return callers[r.NodeID] })
	prefer("callees", func(r SearchResult) bool { return callees[r.NodeID] })
	prefer("body", func(r SearchResult) bool { return r.form == parse.BodyCompound })
	prefer("owner", func(r SearchResult) bool {
		for _, h := range seeds {
			s := h.result
			if r.Path == s.Path && strings.TrimSuffix(r.QualifiedName, r.Name) == strings.TrimSuffix(s.QualifiedName, s.Name) {
				return true
			}
		}
		return false
	})
	return nil
}

func (e *Engine) compareRecall(ctx context.Context, wt string, q conceptQuery, save func(string, []conceptHit)) error {
	bm25 := func(words []string) ([]conceptHit, error) {
		if len(words) == 0 {
			return nil, nil
		}
		search := textQuery{table: "nodes_fts_stem", match: orMatch(words), describe: true}
		return textHits(ctx, e.st.DB, wt, search, "", "", conceptWindow)
	}
	lex, err := bm25(q.words)
	if err != nil {
		return err
	}
	save("bm25", lex)
	r := newConceptRanker(q, embedding.Default())
	pool := semanticPool{projection: r.model.Project(r.centroid()), limit: conceptWindow, minimum: .30}
	var sem []conceptHit
	if pool.projection != nil {
		err = e.st.ReadTx(ctx, func(c store.Conn) error {
			sem, err = pool.find(ctx, c, wt, "")
			return err
		})
		if err != nil {
			return err
		}
	}
	both := fuseRecall(lex, sem)
	save("two", both)

	// A third vote measures only strength of local call relationships.
	// Use independent directional degrees and do not count repeated sites.
	var seeds []*conceptHit
	for i := range both[:min(questionWindow, len(both))] {
		seeds = append(seeds, &both[i])
	}
	ops, err := e.localOperations(ctx, wt, seeds)
	if err != nil {
		return err
	}
	var degree localDegree
	for i := range ops {
		degree.count(&ops[i])
	}
	slices.SortStableFunc(ops, func(a, b linkedOperation) int {
		return cmp.Compare(degree.support(&b), degree.support(&a))
	})
	var graph []conceptHit
	for _, op := range ops {
		if op.links() != 0 {
			graph = append(graph, op.conceptHit)
		}
	}
	three := fuseRecall(lex, sem, graph)
	save("three", three)

	// Pseudo-relevance feedback. A term must recur in distinct declarations
	// among the five highest-ranked candidates after the structural vote.
	words := localFeedback(q, three)
	var extra []conceptHit
	if len(words) > 0 {
		extra, err = bm25(append(slices.Clone(q.words), words...))
		if err != nil {
			return err
		}
	}
	save("vocabulary", fuseRecall(lex, sem, graph, extra))
	return nil
}

func fuseRecall(lists ...[]conceptHit) []conceptHit {
	score := map[string]float64{}
	var all []conceptHit
	for _, list := range lists {
		seen := map[string]bool{}
		for _, h := range list {
			id := h.result.NodeID
			if seen[id] || h.result.IsTest() {
				continue
			}
			seen[id] = true
			if score[id] == 0 {
				all = append(all, h)
			}
			score[id] += 1 / float64(60+len(seen))
		}
	}
	slices.SortStableFunc(all, func(a, b conceptHit) int {
		return cmp.Compare(score[b.result.NodeID], score[a.result.NodeID])
	})
	return all
}

func localFeedback(q conceptQuery, hits []conceptHit) []string {
	count := map[string]int{}
	var words []string
	for _, h := range hits[:min(questionPage, len(hits))] {
		for _, w := range searchWords(h.result.QualifiedName+" "+h.documentation, 24) {
			if len(w) < 3 || slices.Contains(q.words, w) || graphFiller(w) || q.intent.filler(w) {
				continue
			}
			count[w]++
			if count[w] == 2 {
				words = append(words, w)
			}
		}
	}
	slices.SortStableFunc(words, func(a, b string) int { return cmp.Compare(count[b], count[a]) })
	return words[:min(3, len(words))]
}

func TestRecallFusionCountsOneVotePerList(t *testing.T) {
	h := func(id string) conceptHit {
		return conceptHit{result: SearchResult{NodeID: id, QualifiedName: id}}
	}
	a, b, c := h("submitInvoice"), h("collectInvoice"), h("delivery")
	a.documentation = "shipping shipping shipping"
	d := h("other")
	d.result.isTest = true
	top := fuseRecall([]conceptHit{d, a, a, b}, []conceptHit{c, b})
	if got := recallIDs(top); !slices.Equal(got, []string{"collectInvoice", "submitInvoice", "delivery"}) {
		t.Fatalf("order = %v", got)
	}
	if got := localFeedback(parseConcept("When do we collect payments?"), top); !slices.Equal(got, []string{"invoice"}) {
		t.Fatalf("feedback = %v", got)
	}
}
