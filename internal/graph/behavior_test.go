package graph

import (
	"slices"
	"strings"
	"testing"
)

// Swap the implementation and client languages. The public operation
// orchestrates two stages but no declaration repeats the whole question.
func TestBehaviorAcrossLanguages(t *testing.T) {
	for _, tc := range []struct {
		language, source, client, wrapper, run string
	}{
		{"rs", `fn decode_frame(raw: u8) -> u8 { raw >> 1 }
fn verify_frame(frame: u8) -> bool { frame > 0 }
pub fn ingest_frame(raw: u8) -> bool { verify_frame(decode_frame(raw)) }`,
			"py", `def frame_decoding_and_verification(raw):
    return client.request(raw)
def frame_decoding_start(raw):
    return client.start(raw)
def frame_verification_status(raw):
    return client.status(raw)
`, "ingest_frame"},
		{"ts", `function decodeFrame(raw: number) { return raw >> 1 }
function verifyFrame(frame: number) { return frame > 0 }
export function ingestFrame(raw: number) { return verifyFrame(decodeFrame(raw)) }`,
			"go", `package client
func FrameDecodingAndVerification(raw byte) bool { return request(raw) }
func FrameDecodingStart(raw byte) bool { return start(raw) }
func FrameVerificationStatus(raw byte) bool { return status(raw) }
`, "ingestFrame"},
		{"go", `package service
func DecodeFrame(raw byte) byte { return raw >> 1 }
func VerifyFrame(frame byte) bool { return frame > 0 }
func IngestFrame(raw byte) bool { return VerifyFrame(DecodeFrame(raw)) }`,
			"ts", `export function frameDecodingAndVerification(raw: number) { return client.request(raw) }
export function frameDecodingStart(raw: number) { return client.start(raw) }
export function frameVerificationStatus(raw: number) { return client.status(raw) }
`, "IngestFrame"},
		{"py", `def decode_frame(raw):
    return raw >> 1
def verify_frame(frame):
    return frame > 0
def ingest_frame(raw):
    return verify_frame(decode_frame(raw))
`,
			"rs", `pub fn frame_decoding_and_verification(raw: u8) -> bool { request(raw) }
pub fn frame_decoding_start(raw: u8) -> bool { start(raw) }
pub fn frame_verification_status(raw: u8) -> bool { status(raw) }
`, "ingest_frame"},
	} {
		t.Run(tc.language, func(t *testing.T) {
			entry, client := "codec."+tc.language, "client."+tc.client
			e, wt := indexedWorktree(t, map[string][]byte{entry: []byte(tc.source), client: []byte(tc.wrapper)})
			for _, mode := range []string{"0", "fast", "1"} {
				t.Setenv("RECARTO_SEMANTIC", mode)
				const question = "How does frame decoding and verification work?"
				hits, err := e.Search(t.Context(), wt, question, "", "", 5)
				if err != nil || len(hits) == 0 || hits[0].Name != tc.run {
					t.Errorf("%s: expected %s first, got %v, %v", mode, tc.run, qualNames(hits), err)
				}
				page, err := e.SearchOverview(t.Context(), wt, question, 3)
				if err != nil || !slices.Equal(qualNames(page), qualNames(hits[:min(len(hits), 3)])) {
					t.Errorf("%s: different explicit page %v, %v", mode, qualNames(page), err)
				}
				// Referring specifically to the client is a different task.
				request, err := e.Search(t.Context(), wt, "How does the client start frame decoding?", "", "", 1)
				if err != nil || len(request) == 0 || request[0].Path != client {
					t.Errorf("%s: lost client: %v, %v", mode, qualNames(request), err)
				}
			}
		})
	}
}

func TestBehaviorIntent(t *testing.T) {
	for _, q := range []string{
		"How do I get an API token?", "How do we run builds?",
		"How is DecodeFrame called?", "Which tests cover frame decoding?",
		"How does this work in codec.py?", "Explain where the worker is defined",
		"verified frame delivery", "GetWork",
	} {
		if parseConcept(q).explain {
			t.Errorf("unexpected expansion for %q", q)
		}
	}
	for _, tc := range []struct{ query, words string }{
		{"How do frames get decoded and verified?", "frames decoded verified"},
		{"How does a work queue work across hosts?", "work queue hosts"},
		{"Please explain how workers get isolated for sessions.", "workers isolated sessions"},
		{"How does GetSeed work?", "get seed"},
		{"Walk me through frame compression and storage", "frame compression storage"},
	} {
		q := parseConcept(tc.query)
		if !q.explain || strings.Join(q.words, " ") != tc.words {
			t.Errorf("%q: got %v, want %s", tc.query, q.words, tc.words)
		}
	}
}

func TestBehaviorVocabulary(t *testing.T) {
	for _, pair := range [][2]string{{"verify", "verification"}, {"indexing", "indexer"}, {"retrieval", "retrieve"}, {"reserve", "reservation"}, {"decoded", "decoder"}} {
		if !relatedWord(pair[0], pair[1]) || !relatedWord(pair[1], pair[0]) {
			t.Errorf("lost derived spelling %v", pair)
		}
	}
	for _, pair := range [][2]string{{"retry", "retrieval"}, {"verify", "verifiable"}, {"release", "relearning"}, {"order", "ordinal"}, {"short", "shortcuts"}, {"read", "ready"}, {"merger", "mergingly"}} {
		if relatedWord(pair[0], pair[1]) {
			t.Errorf("credited a shared prefix %v", pair)
		}
	}
}

func TestBehaviorRespectsScope(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e, wt := indexedWorktree(t, map[string][]byte{
		"gateway.py":      []byte("def decode_frame(data): pass\ndef verify_frame(data): pass\ndef ingest_frame(data): return verify_frame(decode_frame(data))\n"),
		"other.py":        []byte("def ingest_frame(data): return 1\n"),
		"client.ts":       []byte("export function frameDecodingAndVerification(raw: string) { return client.send(raw) }"),
		"gateway_test.py": []byte("def test_frame_decoding_and_verification(): pass\n"),
	})
	const query = "How does frame decoding and verification work?"
	full, err := e.Search(t.Context(), wt, query, "", "", 200)
	if err != nil || len(full) < 3 || full[0].Path != "gateway.py" {
		t.Fatalf("unexpected full page: %v, %v", qualNames(full), err)
	}
	for i, h := range full {
		if h.Score != 1/float64(1+i) || i > 0 && full[i-1].IsTest() && !h.IsTest() {
			t.Fatalf("unexpected result order: %v", full)
		}
	}
	for _, limit := range []int{1, 2, 5} {
		small, err := e.Search(t.Context(), wt, query, "", "", limit)
		if err != nil || !slices.Equal(qualNames(small), qualNames(full[:min(limit, len(full))])) {
			t.Errorf("unstable page %d: %v, %v", limit, qualNames(small), err)
		}
	}
	client, err := e.Search(t.Context(), wt, query, "function", "typescript", 5)
	if err != nil || len(client) != 1 || client[0].Path != "client.ts" {
		t.Errorf("language or kind leaked: %v, %v", qualNames(client), err)
	}
	local, err := e.SearchInFiles(t.Context(), wt, query, []string{"client.ts"}, 5)
	if err != nil || len(local) != 1 || local[0].Path != "client.ts" {
		t.Errorf("file scope leaked: %v, %v", qualNames(local), err)
	}
}

func TestBehaviorRequiresCorroboration(t *testing.T) {
	operation := func(id, path string, terms topicWords) *behaviorEvidence {
		r := SearchResult{NodeID: id, Path: path, Kind: "function", Score: 1}
		return &behaviorEvidence{name: terms, scope: terms, node: newOverviewNode(r, topicInName)}
	}
	index := behaviorIndex{"one": operation("one", "lib", 3), "two": operation("two", "lib", 5)}
	words := []string{"frame", "decoding", "verification"}
	for _, tc := range []struct {
		path       string
		confidence float64
		want       bool
	}{{"lib", .45, true}, {"client", .45, false}, {"client", .9, true}} {
		b := operation("entry", tc.path, 1)
		b.node.calls = []overviewCall{{target: "one", confidence: .9}, {target: "two", confidence: tc.confidence}}
		if _, ok := b.coordinator(index, words); ok != tc.want {
			t.Errorf("%+v: got %v", tc, ok)
		}
	}
	b := operation("entry", "lib", 1)
	b.node.calls = []overviewCall{{target: "one", confidence: .9}}
	if _, ok := b.coordinator(index, words); ok {
		t.Error("credited a single operation")
	}
}

func TestBehaviorCallsStayInsideOneSnapshot(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const code = `package demo
func PrepareAndSendUpload() { PrepareUpload(); SendUpload() }
func PrepareUpload() {}
func SendUpload() {}
func Different() {}
`
	e, wt := indexedWorktree(t, map[string][]byte{"transfer.go": []byte(code)})
	read := func() map[string]SearchResult {
		hits, err := e.Search(t.Context(), wt, "How do uploads prepare and send?", "", "", 6)
		if err != nil {
			t.Fatal(err)
		}
		m := make(map[string]SearchResult)
		for _, h := range hits {
			m[h.Name] = h
		}
		for _, name := range []string{"PrepareAndSendUpload", "PrepareUpload", "SendUpload"} {
			if !m[name].BehaviorMatch() {
				t.Fatalf("no %s in %v", name, qualNames(hits))
			}
		}
		return m
	}
	before := read()
	site, ok := before["PrepareAndSendUpload"].CallTo(before["SendUpload"])
	if !ok || site.Line != 2 || site.StartByte != strings.Index(code, "; SendUpload()")+2 {
		t.Fatalf("wrong site %+v, %v", site, ok)
	}

	lead, step := before["PrepareAndSendUpload"], before["SendUpload"]
	if !step.NamedStep(lead) || !lead.NamedStep(step) || before["PrepareUpload"].NamedStep(step) {
		t.Error("named steps must have a direct link to the leader")
	}
	unrelated := *step.links
	unrelated.name = 0 // same call, but no term in the operation name
	step.links = &unrelated
	if step.NamedStep(lead) {
		t.Error("promoted an incidental call")
	}

	// An alternative target outside the page still makes this site
	// ambiguous. An independent call on the same line remains usable.
	_, err := e.st.DB.ExecContext(t.Context(), `INSERT INTO edge_candidates(edge_id,dst_node_id,confidence,method)
	SELECT (SELECT id FROM edges WHERE src_node_id=? AND kind='calls' AND start_byte=?), id, .8,'test'
	FROM nodes WHERE name='Different'`, before["PrepareAndSendUpload"].NodeID, site.StartByte)
	if err != nil {
		t.Fatal(err)
	}
	after := read()
	if _, ok := after["PrepareAndSendUpload"].CallTo(after["SendUpload"]); ok {
		t.Error("ambiguous call escaped")
	}
	if _, ok := after["PrepareAndSendUpload"].CallTo(after["PrepareUpload"]); !ok {
		t.Error("lost independent call")
	}
	if after["SendUpload"].NamedStep(lead) || after["SendUpload"].NamedStep(after["PrepareAndSendUpload"]) {
		t.Error("an ambiguous or unrelated site cannot identify a step")
	}
	if _, ok := before["PrepareAndSendUpload"].CallTo(after["SendUpload"]); ok {
		t.Error("combined independent snapshots")
	}
}

func TestBehaviorPrefersAnotherOperationOnTheSameReceiver(t *testing.T) {
	// Both alternatives are in the same file and support the missing
	// term. An independent owner should not crowd out the direct peer.
	query := parseConcept("How does the ledger store and remove entries?")
	lex := newConceptRanker(query, nil)
	var hits []*conceptHit
	for _, name := range []string{"Ledger.store", "Archive.remove", "Ledger.remove"} {
		h := &conceptHit{result: SearchResult{NodeID: name, Path: "lib.rs", Kind: "method",
			Name: name[lastDot(name)+1:], QualifiedName: name, Score: 1}}
		h.behavior = lex.describe(h)
		hits = append(hits, h)
	}
	coverBehavior(hits)
	if hits[1].result.QualifiedName != "Ledger.remove" {
		t.Errorf("missing complementary method: %+v", hits[1].result)
	}
	if _, ok := hits[0].result.CallTo(hits[1].result); ok {
		t.Errorf("inferred a call from the receiver name")
	}
}

func TestBehaviorCreditsNameOrder(t *testing.T) {
	r := newConceptRanker(conceptQuery{words: []string{"sort", "file", "size", "descending"}, explain: true}, nil)
	for _, tc := range []struct {
		name string
		want float64
	}{
		{"sortByFileSizeDescending", 1},
		{"sort_by_file_size", 2.0 / 3},
		{"file_size", 1.0 / 3},
		{"sort_by", 0},
		{"SizeFileSort", 0},
		{"SortArchiveFile", 0},
	} {
		if got := r.phrase(searchWords(tc.name, 24)); got != tc.want {
			t.Errorf("phrase %q: got %f, want %f", tc.name, got, tc.want)
		}
	}
}

func TestBehaviorNeedsSupportForOneNewWord(t *testing.T) {
	lex := newConceptRanker(conceptQuery{words: []string{"upload", "stream", "compress"}, explain: true}, nil)
	makeHit := func(file, name, doc string) *conceptHit {
		result := SearchResult{NodeID: name, Kind: "function", Name: name, QualifiedName: name, Path: file, Score: 1}
		h := &conceptHit{result: result, documentation: doc}
		h.behavior = lex.describe(h)
		return h
	}
	page := behaviorPage{seen: map[behaviorGroup]int{}, connected: map[string]float64{}}
	page.add(makeHit("http.py", "upload", "stream").behavior)
	other := makeHit("audio.py", "compress", "")
	if score := page.score(other); score >= other.result.Score {
		t.Errorf("isolated word earned coverage: %f", score)
	}
	for _, h := range []*conceptHit{
		makeHit("http.py", "compress", ""),         // same source
		makeHit("reader.py", "stream", ""),         // described by the lead
		makeHit("codec.py", "compress_stream", ""), // multiple terms
	} {
		if page.score(h) <= h.result.Score {
			t.Errorf("lost complementary evidence for %q", h.result.Name)
		}
	}
	page.connected[other.result.NodeID] = .9
	if page.score(other) <= other.result.Score {
		t.Error("lost independently resolved call")
	}
}

func TestBehaviorRanksGraphTestsWithinEvidenceBands(t *testing.T) {
	r := SearchResult{links: &resultLinks{group: &resultGroup{behaviorWords: []string{"frame", "decode", "verify"}}}}
	tests := []ImpactSite{
		{Depth: 1, Confidence: "high", Symbol: "initialize"},
		{Depth: 1, Confidence: "high", Symbol: "test_decode_frame"},
		{Depth: 1, Confidence: "high", Symbol: "test_verify_frame"},
		{Depth: 1, Confidence: "medium", Symbol: "test_verify_frame_decoding"},
		{Depth: 2, Confidence: "high", Symbol: "test_round_trip"},
		{Depth: 2, Confidence: "medium", Symbol: "test_startup", Path: "frame/server_test.go", Via: "decodeFrame"},
		{Depth: 2, Confidence: "medium", Symbol: "round_trip", Path: "tests/FrameTest.java"},
	}
	original := slices.Clone(tests)
	want := []ImpactSite{tests[1], tests[2], tests[0], tests[3], tests[4], tests[6]}
	if got := r.TestsForTask(tests); !slices.Equal(got, want) {
		t.Errorf("unexpected task test order: %+v", got)
	}
	if got := (SearchResult{}).TestsForTask(tests); !slices.Equal(got, original) {
		t.Errorf("changed ordinary impact results: %+v", got)
	}
}

func TestBehaviorKeepsDistinctCallSitesWithoutDuplicatingLinks(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	code := "package demo\nfunc SendUpload() {}\nfunc PrepareUpload() {}\n" +
		"func PrepareAndSendUpload() { PrepareUpload();\n" +
		strings.Repeat("SendUpload(); SendUpload()\n", maxMatchedSites) + "}\n"
	e, wt := indexedWorktree(t, map[string][]byte{"transfer.go": []byte(code)})
	get := func() (SearchResult, SearchResult) {
		hits, err := e.Search(t.Context(), wt, "How do uploads prepare and send?", "", "", 6)
		if err != nil {
			t.Fatal(err)
		}
		matches := make(map[string]SearchResult)
		for _, h := range hits {
			matches[h.Name] = h
		}
		return matches["PrepareAndSendUpload"], matches["SendUpload"]
	}
	caller, target := get()
	sites := caller.CallSitesTo(target)
	if len(sites) != maxMatchedSites || len(caller.links.calls) != 2 || target.links.users != 1 {
		t.Fatalf("want two edges, one caller and bounded sites, got %v", sites)
	}
	first, ok := caller.CallTo(target)
	if !ok || first != sites[0] || first.Line != 5 || sites[1].Line != first.Line || sites[1].StartByte <= first.StartByte {
		t.Fatalf("incorrect primary or same-line sites: %v", sites)
	}
	// The output must not alias data retained by the index snapshot.
	sites[1].Line = -1
	if caller.CallSitesTo(target)[1].Line != 5 {
		t.Fatal("returned mutable snapshot storage")
	}
	otherCaller, _ := get()
	if len(otherCaller.CallSitesTo(target)) != 0 {
		t.Fatal("mixed sites from different searches")
	}
}

func TestBehaviorFoldsDocumentedOverloadWrapperOntoSameFileWorker(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const javaSrc = `package nodes;
public class Element {
    /** Collects normalized own text when handling line break elements. */
    public String ownText() {
        StringBuilder sb = new StringBuilder();
        ownText(sb);
        return sb.toString();
    }
    private void ownText(StringBuilder accum) {
        for (int i = 0; i < 3; i++) {
            accum.append(' ');
        }
    }
}
`
	e, wt := indexedWorktree(t, map[string][]byte{"Element.java": []byte(javaSrc)})
	for _, q := range []string{
		"How is a line break element treated when collecting own text?",
		"Why does a line break element add a space when collecting own text?",
		"When collecting own text, where is a line break element handled?",
	} {
		hits, err := e.Search(t.Context(), wt, q, "", "", 5)
		if err != nil || len(hits) == 0 || hits[0].Name != "ownText" || hits[0].Line != 9 {
			t.Fatalf("%q: expected documented overload to fold onto worker at line 9, got %+v, %v", q, hits, err)
		}
	}
}
