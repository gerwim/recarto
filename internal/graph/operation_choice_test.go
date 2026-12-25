package graph

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/parse"
)

func apiHit(name string) *conceptHit {
	return &conceptHit{result: SearchResult{NodeID: name, Name: name, QualifiedName: "Packet." + name, Kind: "method", Path: "lib/packet.rb", fileHash: "r1", form: parse.BodyCompound}}
}

func TestPreferOperationPreservesPeerEvidence(t *testing.T) {
	const write = "How do I write a packet header?"
	const skip = "How do I make the payload visible without expanding a packet?"
	for _, tt := range []struct {
		query, first, second string
		move                 bool
	}{
		{write, "ReadHeader", "WriteHeader", true},
		{"Which method writes a packet header?", "ReadHeader", "WriteHeader", true},
		{write, "ReadHeader", "WriteBody", false},
		{write, "WriteHeader", "ReadHeader", false},
		{write, "ReadHeader", "HeaderWriter", false},
		{"How do I read a header and write a packet?", "ParseHeader", "WriteHeader", false},
		{skip, "expand", "visible", true},
		{skip, "expand", "packet", false},
		{skip, "expand", "expandVisible", false},
		{skip, "expandPayload", "visible", false},
		{"How do I expand a payload without expanding a packet?", "expand", "payload", false},
		{"Where does the packet registry write a header?", "ReadHeader", "WriteHeader", false},
	} {
		q := parseConcept(tt.query)
		a, b := apiHit(tt.first), apiHit(tt.second)
		ranked := []*conceptHit{a, b}
		scoreByPosition(ranked)
		q.preferOperation(ranked)
		if (ranked[0] == b) != tt.move || ranked[0] == ranked[1] || ranked[0].result.Score != 1 || ranked[1].result.Score != .5 {
			t.Errorf("%s (%s/%s): %s (%v)", tt.query, tt.first, tt.second, ranked[0].result.Name, q.words)
		}
	}
}

func TestPreferOperationRespectsBoundaries(t *testing.T) {
	for name, change := range map[string]func(*conceptQuery, *SearchResult){
		"other owner":      func(_ *conceptQuery, b *SearchResult) { b.QualifiedName = "Writer.WriteHeader" },
		"other file":       func(_ *conceptQuery, b *SearchResult) { b.Path = "src/interface.rb" },
		"other revision":   func(_ *conceptQuery, b *SearchResult) { b.fileHash = "r2" },
		"test":             func(_ *conceptQuery, b *SearchResult) { b.isTest = true },
		"class":            func(_ *conceptQuery, b *SearchResult) { b.Kind = "class" },
		"explicit subject": func(q *conceptQuery, _ *SearchResult) { q.hints.Names = []string{"ReadHeader"} },
		"explicit files":   func(q *conceptQuery, _ *SearchResult) { q.files = []string{"lib/packet.rb"} },
		"test intent":      func(q *conceptQuery, _ *SearchResult) { q.intent = testSearch },
		"explanation":      func(q *conceptQuery, _ *SearchResult) { q.explain = true },
	} {
		q := parseConcept("How do I write a packet header?")
		a, b := apiHit("ReadHeader"), apiHit("WriteHeader")
		change(&q, &b.result)
		ranked := []*conceptHit{a, b}
		q.preferOperation(ranked)
		if ranked[0] != a {
			t.Errorf("%s reordered a protected result", name)
		}
	}
}

func TestOperationGroupRequiresRepeatedIndependentDescriptions(t *testing.T) {
	q := parseConcept("How do I obtain the correct size of a packet?")
	r := newConceptRanker(q, nil)
	a, b, c, d, e := apiHit("Load"), apiHit("Read"), apiHit("Count"), apiHit("Next"), apiHit("Length")
	page := []*conceptHit{a, b, c, d, e}
	for _, h := range []*conceptHit{a, c, e} {
		h.documentation = "return packet size"
	}
	group := func() []int { return r.repeatedOperations(page, map[string]bool{}) }
	if got := group(); !slices.Equal(got, []int{0, 2, 4}) {
		t.Fatalf("peers %v, words %v", got, q.words)
	}
	for key, change := range map[string]func(*conceptHit){
		"path":          func(h *conceptHit) { h.result.Path = "src/lib.rb" },
		"hash":          func(h *conceptHit) { h.result.fileHash = "next" },
		"documentation": func(h *conceptHit) { h.documentation = "return packet" },
		"missing body":  func(h *conceptHit) { h.result.form = parse.BodyUnknown },
		"fixture":       func(h *conceptHit) { h.result.isTest = true },
		"alias":         func(h *conceptHit) { *h = *a },
	} {
		old := *c
		change(c)
		if got := group(); len(got) != 0 {
			t.Errorf("%s grouped %v", key, got)
		}
		*c = old
	}
}

func TestOperationComparisonKeepsConfirmedLeadsAndReusesLink(t *testing.T) {
	a, b, c, d, e := apiHit("One"), apiHit("Two"), apiHit("Three"), apiHit("Four"), apiHit("Five")
	raw, linked := apiHit("Six"), apiHit("Six")
	linked.result.links = &resultLinks{}
	ranked := []*conceptHit{a, b, c, d, e, linked}
	scoreByPosition(ranked)
	group := []int{0, 1, 2, 4}
	window := []*conceptHit{a, b, c, e, raw}
	// Both leaders are protected. A small improvement, a low absolute
	// score or a different revision can't justify displacing anyone.
	run := func(weak, alt float32) []*conceptHit {
		return replaceOperation(slices.Clone(ranked), group, window, []float32{1}, [][]float32{{.1}, {.2}, {.8}, {weak}, {alt}})
	}
	if !slices.Equal(run(.54, .59), ranked) || !slices.Equal(run(.22, .37), ranked) {
		t.Error("weak alternative changed the page")
	}
	raw.result.fileHash = "r2"
	if !slices.Equal(run(.44, .8), ranked) {
		t.Error("different revision changed the page")
	}
	raw.result.fileHash = "r1"
	got := run(.51, .68)
	if !slices.Equal(got, []*conceptHit{a, b, c, d, linked, e}) || got[4].result.Score <= got[5].result.Score {
		t.Errorf("wrong peer replaced or link lost: %v", got)
	}
}

func TestCompareOperationsOnlyEncodesSupportedPeers(t *testing.T) {
	q := parseConcept("How do I obtain the correct size of a packet?")
	r := newConceptRanker(q, embedding.Default())
	e := newTestEngine(t)
	page := []*conceptHit{apiHit("One"), apiHit("Two"), apiHit("Three"), apiHit("Four"), apiHit("Five")}
	for _, h := range page {
		h.documentation = "return packet size"
	}
	other := apiHit("Six")
	other.documentation = "return packet"
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check := func(want error) {
		t.Helper()
		_, err := e.compareOperations(ctx, r, page, []conceptHit{*other})
		if !errors.Is(err, want) {
			t.Fatalf("got %v want %v", err, want)
		}
	}
	check(nil)
	other.documentation = "return packet size"
	other.result.fileHash = "r2"
	check(nil)
	other.result.fileHash = "r1"
	check(context.Canceled)
	q.files = []string{"lib/packet.rb"}
	r = newConceptRanker(q, embedding.Default())
	check(nil)
}
