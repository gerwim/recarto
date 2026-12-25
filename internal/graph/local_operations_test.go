package graph

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/parse"
)

func operationSeeds(t *testing.T, e *Engine, wt string, names ...string) []*conceptHit {
	t.Helper()
	var seeds []*conceptHit
	for _, name := range names {
		got, err := e.SymbolsNamed(t.Context(), wt, []string{name}, 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("seed %s: %v, %v", name, got, err)
		}
		seeds = append(seeds, &conceptHit{result: got[0]})
	}
	return seeds
}

func TestLocalOperationsRequireResolvedCallsInTheSameRevision(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"send.go": []byte(`package sending
func Dispatch(){ Encode(); Encode(); Dispatch(); Flush() }
func Encode(){}
func Observe(){Dispatch()}
func Replay(){Encode()}
func Maybe(){}`),
		"other.go": []byte("package sending\nfunc Flush(){}\nfunc Other(){Dispatch()}"),
	})
	seeds := operationSeeds(t, e, wt, "Dispatch", "Replay")
	ctx := t.Context()
	check := func(root string, want int) map[string]*linkedOperation {
		t.Helper()
		ops, err := e.localOperations(ctx, root, seeds)
		byName := map[string]*linkedOperation{}
		for i := range ops {
			byName[ops[i].result.Name] = &ops[i]
		}
		if err != nil || len(ops) != want || len(byName) != want {
			t.Fatalf("%d operations: %v %v", len(ops), byName, err)
		}
		return byName
	}
	check(t.TempDir(), 0)
	ops := check(wt, 4)
	if a, b, c := ops["Dispatch"], ops["Encode"], ops["Observe"]; a == nil || a.links() != 0 || b == nil || b.callers != 3 || b.callees != 0 || c == nil || c.callees != 1 || c.callers != 0 {
		t.Fatalf("recursion, repetition or cross-file link changed votes: %v", ops)
	}
	// Both call sites now have another plausible resolution.
	if _, err := e.st.DB.ExecContext(ctx, `INSERT INTO edge_candidates(edge_id,dst_node_id,confidence,method)
 SELECT e.id,n.id,0.4,'test' FROM edges e CROSS JOIN nodes n
 WHERE e.src_node_id=? AND e.dst_node_id=? AND n.name='Maybe'`, seeds[0].result.NodeID, ops["Encode"].result.NodeID); err != nil {
		t.Fatal(err)
	}
	if op := check(wt, 4)["Encode"]; op == nil || op.callers != 2 {
		t.Fatalf("ambiguous vote: %+v", op)
	}
	seeds[1].result.fileHash = "different"
	if check(wt, 2)["Encode"] != nil {
		t.Fatal("stale seed supplied a vote")
	}
}

func neighborCheck(t *testing.T, page *operationPage, in *linkedOperation, pos int) func(bool) {
	return func(want bool) {
		t.Helper()
		i, got := page.selectNeighbor([]*linkedOperation{in})
		if (got != nil) != want || got != nil && (i != pos || got != in) {
			t.Fatalf("replacement at %d: %+v, want selected=%t at %d", i, got, want, pos)
		}
	}
}

func TestNeighborSelectionRetainsTopicsAndDocumentedActions(t *testing.T) {
	const a, b, c = 1, 2, 4
	op := func(score float64, name, body topicWords) *linkedOperation {
		return &linkedOperation{conceptHit: conceptHit{result: SearchResult{Score: score}, behavior: &behaviorEvidence{name: name, scope: name}}, body: body, callers: 1}
	}
	page := operationPage{op(0, a, a), op(0, b, b), op(1, c, c), op(3, a, a), op(3, b, b)}
	extra := op(2, a, a|b)
	check := neighborCheck(t, &page, extra, 2)
	check(false) // Would lose topic c.
	extra.body |= c
	check(true)
	page[2].behavior.doc = a | b | c
	check(false) // Would drop the documented action.
	page[2].behavior.doc = 0
	extra.body = a | b
	page[2].body = b
	page[2].behavior.name, page[2].behavior.scope = 0, b
	page[2].behavior.doc = c
	check(false) // Gaining a body match must not drop unique documented topic c.
	page[2].body, page[2].behavior.name, page[2].behavior.scope, page[2].behavior.doc = c, c, c, 0
	extra.body |= c
	extra.callers = 1 << 2
	check(false) // Only link is to the operation being removed.
	extra.callers, extra.callees, extra.result.form = 0, 1, parse.BodySimple
	check(false) // Only wraps the first operation.
	extra.behavior.name = c
	check(true)
}

func TestNeighborReviewRequiresCurrentVisibleSource(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	const src = `package handling
func ProcessPackets(){RetryExpiredPackets()}
func DropPacket(){}
func ShowPacket(){}
func ReadPacket(){}
func ListPackets(){}
func RetryExpiredPackets(){ for _, packet := range expired {retry(packet)} }`
	const path = "packets.go"
	e, wt := indexedWorktree(t, map[string][]byte{path: []byte(src)})
	gitInit(t, wt)
	q := conceptQuery{words: []string{"retry", "expired", "packets"}, question: true, explain: true}
	r := newConceptRanker(q, embedding.Default())
	seeds := operationSeeds(t, e, wt, "ProcessPackets", "DropPacket", "ShowPacket", "ReadPacket", "ListPackets")
	review := func(ctx context.Context) ([]*conceptHit, error) {
		return e.reviewNeighbors(ctx, &sourceCheckout{worktree: wt}, r, slices.Clone(seeds))
	}
	check := func(want bool) {
		t.Helper()
		got, err := review(t.Context())
		if err != nil || len(got) < 5 || got[0] != seeds[0] || got[1] != seeds[1] || (got[4].result.Name == "RetryExpiredPackets") != want {
			t.Fatalf("selected=%t: %v %v", want, got, err)
		}
		if want && (len(got) != 6 || got[5] != seeds[2] || got[4].result.fileHash != seeds[0].result.fileHash) {
			t.Fatal("lost definition or wrong revision")
		}
	}
	check(true)
	writeFile(t, wt, ".gitignore", path+"\n")
	check(false)
	writeFile(t, wt, ".gitignore", "")
	writeFile(t, wt, path, src+" ")
	check(false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := review(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestNeighborSelectionKeepsDocumentedTopicsWithoutCodeMatches(t *testing.T) {
	const a, b, c = 1, 2, 4
	op := func(name, scope, doc topicWords, similarity float64) *linkedOperation {
		behavior := &behaviorEvidence{name: name, scope: scope, doc: doc}
		return &linkedOperation{conceptHit: conceptHit{behavior: behavior}, semantic: similarity}
	}
	leader := op(a, a, 0, 0)
	out := op(0, b, c, .30)
	page := operationPage{leader, leader, out, leader, leader}
	in := op(0, a, b|c, .45)
	in.callees = 1
	in.result.Score = .20
	check := neighborCheck(t, &page, in, 2)
	check(true)
	in.semantic = .35
	check(false) // Weak similarity despite covering the terms.
	in.semantic = .45
	out.semantic = .46
	check(false) // The incumbent is a better contextual match.
	out.semantic = .30
	out.behavior.name = b
	check(false)
	out.behavior.name = 0
	in.behavior.doc = a | b
	check(false) // Would lose a term found only in the documentation.
	leader.behavior.doc = c
	check(true)
	out.body = b
	check(false) // A documented delegate cannot replace matching code.
}

func TestNeighborConnectsVisibleOperations(t *testing.T) {
	const file, decode, other = 1, 2, 4
	op := func(name, body topicWords) *linkedOperation {
		return &linkedOperation{
			conceptHit: conceptHit{behavior: &behaviorEvidence{name: name, scope: name}},
			body:       body,
		}
	}
	caller, callee := op(file, file|decode), op(file, file)
	out := op(0, 0)
	out.behavior.doc = file
	out.semantic = .45
	page := operationPage{caller, callee, caller, callee, out}
	in := op(decode, decode)
	in.callers, in.callees = 1, 2
	in.semantic = .2
	in.result.Score = .2
	check := neighborCheck(t, &page, in, 4)
	check(true)
	in.callees = 1
	check(false) // Reciprocal calls with the same operation.
	in.callees = 1 << questionPage
	check(false) // Delegate is outside the page.
	in.callees = 1 << 4
	check(false) // Would remove the delegate.
	in.callees = 2
	callee.behavior.name |= decode
	check(false) // The name is already visible.
	callee.behavior.name = file
	caller.body = file
	check(false) // No corroborating match.
	caller.body |= decode
	out.behavior.doc |= other
	check(false)
	out.behavior.doc = file
	out.behavior.name = file
	check(false)
	out.behavior.name = 0
	out.body = file
	check(false)
}

func TestNeighborSelectionRequiresNewTermAndStrongestMatchForSmallGains(t *testing.T) {
	const a, b = 1, 2
	op := func(score, similarity float64, name topicWords) *linkedOperation {
		return &linkedOperation{
			conceptHit: conceptHit{result: SearchResult{Score: score}, behavior: &behaviorEvidence{name: name, scope: name}},
			body:       a, callers: 1, semantic: similarity,
		}
	}
	leader := op(2, 0, a)
	other := op(2, .5, a)
	page := operationPage{leader, leader, op(1, .4, a), other, other}
	extra := op(1.05, .49, b)
	check := neighborCheck(t, &page, extra, 2)
	check(false)
	extra.semantic = .55
	check(true)
	leader.behavior.scope |= b
	check(false)
}

func TestPageProtectsDistinctOperationsFromRepeatedNames(t *testing.T) {
	op := func(name string, score float64) *linkedOperation {
		return &linkedOperation{conceptHit: conceptHit{result: SearchResult{QualifiedName: name, Path: "events.rs", Score: score, form: parse.BodyCompound}, behavior: &behaviorEvidence{name: 1, scope: 3}}, body: 3}
	}
	page := operationPage{op("queue_event", 4), op("validate", 4), op("parse", 4), op("persist", 4), op("notify", 1)}
	page[2].behavior.name, page[4].behavior.name = 2, 2
	// The candidate narrowly clears the margin for replacing code. It
	// already occurs as a delegate with exactly the same topical evidence.
	next := op("queue_event_with_retry", 1.56)
	next.callers = 1
	check := func(want bool) {
		t.Helper()
		at, got := page.selectNeighbor([]*linkedOperation{next})
		if (got != nil) != want || got != nil && at != 4 {
			t.Fatalf("selected %v at %d, want replacement %t", got, at, want)
		}
	}
	check(false)
	next.result.QualifiedName = "QueueEvent"
	check(false)
	next.result.QualifiedName = "queue_event_with_retry"
	next.body |= 4
	check(true) // The delegate explains another part of the task.
	next.body = 3
	next.result.QualifiedName = "queue_response"
	check(true) // A matching verb alone is insufficient.
	next.result.QualifiedName = "QueueEvent"
	next.callers = 2
	check(true) // The link is to an unrelated operation.
}

func TestCoversOperationRetainsCalleeEvidence(t *testing.T) {
	op := func(scope, via topicWords) *conceptHit {
		return &conceptHit{result: SearchResult{Name: "dispatch", Kind: "function", Language: "python", form: parse.BodyCompound}, behavior: &behaviorEvidence{name: 1, scope: scope, via: via}}
	}
	lead := op(1, 6)
	candidate := op(3, 0)
	if coversOperation(candidate, lead) {
		t.Fatal("the namesake omits a step supported by a call")
	}
	candidate.behavior.via = 4
	if !coversOperation(candidate, lead) {
		t.Fatal("scope and verified calls together cover the lead")
	}
}

func TestNeighborSelectionAcceptsMoreSpecificNamedCode(t *testing.T) {
	const entries, load, evict = 1, 2, 4
	op := func(score, similarity float64, body topicWords) *linkedOperation {
		return &linkedOperation{
			conceptHit: conceptHit{result: SearchResult{Score: score}, behavior: &behaviorEvidence{name: entries, scope: entries}},
			body:       body, semantic: similarity,
		}
	}
	leader := op(2, 0, entries)
	other := op(2, .5, entries)
	out := op(1, .41, entries|load)
	page := operationPage{leader, leader, out, other, other}
	in := op(1.1, .45, entries|load|evict)
	in.callers = 1
	check := neighborCheck(t, &page, in, 2)
	check(true)
	in.body = out.body
	check(false)
	in.body = entries | load | evict
	in.semantic = .4
	check(false)
	in.semantic = .45
	in.callers = 1 << questionPage
	check(false)
	in.callers = 1
	in.behavior.name = evict
	check(false)
	in.behavior.name = entries | evict
	check(false) // A differently named action must clear the full margin.
	in.behavior.name = entries
	leader.behavior.name, other.behavior.name = load, load
	check(false) // Preserve the usual margin for a unique named result.
}
