package graph

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A label helper and many UI wrappers can have the strongest name matches
// without explaining how a feature operates. No application-specific names
// are needed to distinguish the model, shared lookup and its callers.
func TestFeatureOverview(t *testing.T) {
	files := map[string][]byte{
		"domain.cs": []byte(`
public record Shipment(int Id);
public static class Shipments {
    public static bool Check(Shipment s) => Weight(s) && Address(s);
    static bool Weight(Shipment s) => true;
    static bool Address(Shipment s) => true;
}`),
		"store.cs": []byte(`public class ShipmentRepository {
     public static Shipment Load() => new Shipment(1);
 }`),
		"dispatch.cs": []byte(`public class ShipmentDispatch {
     public void Schedule() {
         var item = ShipmentRepository.Load();
         if (Shipments.Check(item)) Submit(item);
     }
     void Submit(Shipment item) {}
     void Retry(){ Schedule(); }
     void Start(){ Schedule(); }
 }`),
		"tests/Rules.cs": []byte(`class Rules {
    void RejectsBadAddress(){ Shipments.Check(new Shipment(1)); }
    void RejectsExcessWeight(){ Shipments.Check(new Shipment(2)); }
 }`),
		"ui.ts": []byte(`function shipmentForm(){}
function shipmentList(){}
function shipmentEditor(){ shipmentForm(); shipmentList(); }
function show(){ shipmentEditor(); }`),
	}
	var labels strings.Builder
	// Exceed the entire graph budget with another kind of evidence.
	for i := range 2 * overviewWindow {
		fmt.Fprintf(&labels, "function shipmentLabel%d(){ return 'title' }\n", i)
	}
	files["labels.ts"] = []byte(labels.String())
	files["other.cs"] = []byte(`class Other { void Export(){ ShipmentRepository.Load(); } void Print(){ ShipmentRepository.Load(); } }`)
	e, wt := indexedWorktree(t, files)
	for _, q := range []string{"How do shipments work?", "how do shipments work", "Give me an overview of shipments", "Explain how shipment works."} {
		hits, err := e.Search(t.Context(), wt, q, "", "", 5)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(hits))
		for _, hit := range hits {
			names = append(names, hit.Name)
		}
		if len(names) == 0 || names[0] != "Shipment" {
			t.Errorf("%q missing primary declaration: %v", q, names)
		}
		for _, want := range []string{"Load", "Check", "Schedule", "shipmentEditor"} {
			if !slices.Contains(names, want) {
				t.Errorf("%q missing %s in %v", q, want, names)
			}
		}
	}
}

func TestOverviewIntent(t *testing.T) {
	for _, test := range []struct{ prompt, want string }{
		{"How do shipments work?", "shipments"},
		{"How do shipments work in Cart?", "shipments"},
		{"Please investigate this across the codebase and tell me what happens today. In particular, how do shipments work? Answer concisely.", "shipments"},
		{"For damaged packages, how do shipments work?", ""},
		{"How do shipments work in the app, end to end?", "shipments"},
		{"Please look at the current implementation. How do shipments work? Answer concisely.", "shipments"},
		{"how do shipments work", "shipments"},
		{"Please explain how a shipment works.", "shipment"},
		{"Could you give me an overview of the payment queues?", "payment queues"},
		{"Can you please walk me through subscriptions?", "subscriptions"},
		{"How does an invoice work in this project?", "invoice"},
		{"How do code reviews work?", "code reviews"},
		{"Explain the refund process", "refund process"},
		{"How   do background jobs   work?", "background jobs"},
		{"Who calls Publish?", ""},
		{"How is Process called?", ""},
		{"Which classes implement Publisher?", ""},
		{"Explain the method publish", ""},
		{"Where is shipping defined?", ""},
		{"Explain \x60Ship\x60", ""},
		{"How does ShipmentQueue work?", ""},
		{"How does queue::flush work?", ""},
		{"Explain queue.go", ""},
		{"How do shipments work after a timeout?", ""},
		{"How do I make refunds work?", ""},
		{"How do shipments work in production?", ""},
		{"How do shipments and orders work?", ""},
		{"Which tests cover refunds?", ""},
		{"Explain why a refund failed", ""},
		{"How can we test the shipment worker?", ""},
		{"How does it work?", ""},
		{"shipments", ""},
	} {
		words := parseConcept(test.prompt).overviewTerms("/src/cart")
		if got := strings.Join(words, " "); got != test.want {
			t.Errorf("%q: got %q, want %q", test.prompt, got, test.want)
		}
	}
}

func TestOverviewScopeAndFallback(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"http/request.go": []byte(`package http
type Request struct{}
func NewRequest() Request { return Request{} }
func SendRequest(r Request) { CheckRequest(r) }
func CheckRequest(r Request) {}
`),
		"http/ui.ts": []byte(`function httpRequestLabel() {}
function httpRequestPreview() {}
`),
		"http/generated/schema.go": []byte(`package http
type HTTPRequest struct{}`),
		"http/request_test.go": []byte(`package http
func TestHTTPRequest() { SendRequest(NewRequest()) }`),
		"manual.go": []byte(`package box
// Save receipts for the customer.
func Persist() {}
func Work() {}`),
	})
	for _, test := range []struct{ query, kind, language, want string }{
		{"How do HTTP requests work?", "", "", "Request"},
		{"Explain HTTP requests", "type", "go", "Request"},
		{"How do requests work?", "function", "typescript", "httpRequestLabel"},
		{"How do receipts work?", "", "", "Persist"},
		{"How do requests work?", "type", "typescript", ""},
		{"How do meteors work?", "", "", ""},
	} {
		hits, err := e.Search(t.Context(), wt, test.query, test.kind, test.language, 8)
		if err != nil {
			t.Fatal(err)
		}
		if test.want == "" && len(hits) != 0 || test.want != "" && (len(hits) == 0 || hits[0].Name != test.want) {
			t.Errorf("%+v: %v", test, qualNames(hits))
		}
		for _, h := range hits {
			if ValueTier(h) != 0 || test.kind != "" && h.Kind != test.kind || test.language != "" && h.Language != test.language {
				t.Errorf("%+v: out of scope %+v", test, h)
			}
		}
	}
}

func TestOverviewUsesResolvedCallsOnce(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"work.cs": []byte(`namespace Store;
public class InvoiceLedger {
    public void Process() {
        Ping();
        Ping();
        Ping();
        Ping();
        Process();
    }
    void Ping() {}
    public void Save() {}
    void First(){ Save(); }
    void Second(){ Save(); }
    void Maybe(dynamic other){ other.Save(); }
}`),
		"other.cs": []byte("namespace Store; class Other { public void Save() {} }"),
	})
	hits, err := e.Search(t.Context(), wt, "How do invoices work?", "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 3 || hits[0].Name != "InvoiceLedger" || hits[1].Name != "Save" {
		t.Fatalf("repeated calls or recursion displaced the shared operation: %v", qualNames(hits))
	}
	named := map[string]SearchResult{}
	for _, h := range hits {
		named[h.Name] = h
	}
	if len(named) != 7 {
		t.Fatalf("expected type and six methods: %v", qualNames(hits))
	}
	if site, ok := named["Process"].CallTo(named["Ping"]); !ok || site.Line != 4 || site.Confidence != "high" {
		t.Errorf("wrong call site: %+v %v", site, ok)
	}
	for _, pair := range [][2]string{{"Process", "Process"}, {"Maybe", "Save"}, {"Ping", "Process"}} {
		if _, ok := named[pair[0]].CallTo(named[pair[1]]); ok {
			t.Errorf("unexpected overview call %v", pair)
		}
	}
}

func TestOverviewWithoutCalls(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"calendar.rs": []byte("pub struct Booking { pub id: u32 }"),
		"labels.py":   []byte("def booking_label(): pass\ndef booking_row(): pass\ndef booking_badge(): pass\n"),
		"storage.py":  []byte("def persist_booking(): pass\n"),
		"api.py":      []byte("def create_booking(): pass\n"),
	})
	const prompt = "How do bookings work?"
	hits, err := e.Search(t.Context(), wt, prompt, "", "", 6)
	if err != nil || len(hits) != 6 || hits[0].Name != "Booking" {
		t.Fatalf("sparse graph results %v: %v", qualNames(hits), err)
	}
	paths := map[string]bool{}
	for _, h := range hits[:4] {
		paths[h.Path] = true
	}
	if len(paths) != 4 {
		t.Fatalf("expected a sample of each source file first: %v", qualNames(hits))
	}
	for _, limit := range []int{1, 2, 4, 5} {
		got, err := e.Search(t.Context(), wt, prompt, "", "", limit)
		if err != nil || !slices.Equal(qualNames(got), qualNames(hits[:limit])) {
			t.Errorf("limit %d: %v, %v", limit, qualNames(got), err)
		}
	}
	guided, err := e.SearchGuided(t.Context(), wt, prompt, []string{"persist_booking"}, "", "", 2)
	if err != nil || len(guided) != 2 || guided[0].Name != "persist_booking" {
		t.Errorf("explicit candidate lost priority: %v, %v", qualNames(guided), err)
	}
}

func TestOverviewDoesNotExpandByNameAlone(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"api.cs": []byte(`class Store {
    public void ApproveRefund() {}
    public void RecordRefund() {}
}`),
		"flow.cs": []byte(`class Screen {
    void Execute(dynamic other) {
        other.ApproveRefund();
        other.RecordRefund();
    }
}`),
	})
	hits, err := e.Search(t.Context(), wt, "How do refunds work?", "", "csharp", 10)
	if err != nil || len(hits) != 2 || slices.Contains(qualNames(hits), "Screen.Execute") {
		t.Errorf("unknown receiver should not expand the topic: %v %v", qualNames(hits), err)
	}
}

func TestOverviewFindsCoordinatorByCallsAlone(t *testing.T) {
	// The operation tying the two steps together never names the
	// feature in its declaration, owner or file path.
	e, wt := indexedWorktree(t, map[string][]byte{
		"api.cs": []byte(`namespace Store;
public static class Refund {
    public static void Approve() {}
    public static void Record() {}
    public static void Preview() {}
    public static void Print() {}
    public static void Display() {}
}`),
		"flow.cs": []byte(`namespace Store;
public class Pipeline {
    public void Execute(){
        Refund.Approve();
        Refund.Record();
    }
    void Probe(){ Refund.Approve(); Refund.Approve(); Refund.Approve(); }
}`),
		"tests/flow.cs":     []byte("namespace Store; class CheckoutTests {void TestBatch(){ Refund.Approve(); Refund.Record(); Refund.Preview(); }}"),
		"generated/auto.cs": []byte("namespace Store; class Generated {void HandleAll(){ Refund.Approve(); Refund.Record(); Refund.Preview(); }}"),
	})
	for _, limit := range []int{5, 12} {
		hits, err := e.Search(t.Context(), wt, "How do refunds work?", "", "csharp", limit)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(hits, func(h SearchResult) bool { return h.Name == "Execute" })
		if len(hits) < 5 || index < 0 || index >= 5 {
			t.Fatalf("missing coordinator: %v", qualNames(hits))
		}
		var links []int
		for _, h := range hits[:5] {
			if site, ok := hits[index].CallTo(h); ok && site.Confidence == "high" {
				links = append(links, site.Line)
			}
		}
		slices.Sort(links)
		if !slices.Equal(links, []int{4, 5}) {
			t.Errorf("want the two actual call sites, got %v", links)
		}
		if slices.ContainsFunc(hits, func(h SearchResult) bool { return h.Name == "Probe" || ValueTier(h) != 0 }) {
			t.Errorf("unrelated helper, generated or test code in %v", qualNames(hits))
		}
	}
}

// Isolate the selection objective from extraction, indexing and how the
// agent phrased its prompt. The second most used helper adds no evidence
// once a more popular one has been selected.
func TestOverviewMarginalCoverage(t *testing.T) {
	node := func(id string, match topicMatch, users, tests int) *overviewNode {
		n := newOverviewNode(SearchResult{
			NodeID: id, Name: id, QualifiedName: id, Path: id + ".go", Kind: "function",
		}, match)
		n.users, n.tests = users, tests
		return n
	}
	helper := node("helper", topicInName, 999, 0)
	shared := node("shared", topicInName, 1000, 0)
	tested := node("tested", topicInName, 1, 1)
	nodes := []*overviewNode{helper, shared, tested}
	got := qualNames(selectOverview(nodes, 2))
	if !slices.Contains(got, "shared") || !slices.Contains(got, "tested") {
		t.Errorf("a redundant helper crowded out independent evidence: %v", got)
	}
	for _, n := range nodes {
		n.users *= 8
	}
	if scaled := qualNames(selectOverview(nodes, 2)); !slices.Equal(scaled, got) {
		t.Errorf("rescaling a channel changed its weight: %v then %v", got, scaled)
	}
}

func TestOverviewFactsRespectOverloads(t *testing.T) {
	node := func(id, name string) *overviewNode {
		return newOverviewNode(SearchResult{NodeID: id, QualifiedName: "Store." + name, Name: name, Kind: "method"}, topicInScope)
	}
	first, second := node("1", "Store"), node("2", "Store")
	caller := node("3", "Coordinator")
	link := overviewFact{first: first, second: caller}
	if got := link.cost(nil); got != 2 {
		t.Errorf("two new endpoints cost %d", got)
	}
	if got := link.cost(map[string]*overviewNode{first.key: first}); got != 1 {
		t.Errorf("one new endpoint costs %d", got)
	}
	if got := link.cost(map[string]*overviewNode{first.key: second}); got != 0 {
		t.Errorf("a different overload authorized the link")
	}
}

func TestOverviewStemmingUsesIndexedMatches(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"model.py": []byte("class Cookie:\n    def renew(self): pass\n"),
		"api.py":   []byte("def cookie_label(): pass\n"),
	})
	hits, err := e.Search(t.Context(), wt, "How do cookies work?", "", "", 3)
	if err != nil || len(hits) != 3 || hits[0].Name != "Cookie" || hits[1].Name != "renew" {
		t.Fatalf("main declaration and local method: %v, %v", qualNames(hits), err)
	}
}

// Give every structural source a chance, even across many batches of
// higher-ranked results. An exact tie must resolve by source position.
func TestOverviewSampling(t *testing.T) {
	const window = 8
	var all []conceptHit
	for i := 59; i >= 0; i-- {
		hit := conceptHit{topic: topicInName, result: SearchResult{
			Kind: "function", Path: fmt.Sprintf("file%02d", i), Score: 10,
		}}
		switch i {
		case 0:
			hit.result.Kind, hit.result.Score = "class", 1
		case 1, 2:
			hit.topic, hit.result.Score = topicInScope, 1
		case 3:
			hit.topic, hit.result.Score = topicInPath, 1
		}
		all = append(all, hit)
	}
	for _, size := range []int{1, 7, 16, len(all)} {
		var kept []conceptHit
		for batch := range slices.Chunk(all, size) {
			kept = sampleOverview(append(kept, batch...), window)
		}
		var got []string
		for _, h := range kept {
			got = append(got, h.result.Path)
		}
		want := []string{"file04", "file05", "file06", "file07", "file00", "file01", "file02", "file03"}
		if !slices.Equal(got, want) {
			t.Errorf("batch of %d: %v, want %v", size, got, want)
		}
	}
}

func TestOverviewSubjectCountsDistinctFiles(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"models.cs": []byte(`
public static class InvoicePresenter {
    public static void Render(){}
    public static void Print(){}
}
public static class InvoiceStore {
    public static void Save(){}
}`),
		"screen.cs": []byte(`
class Screen {
    void Open(){ InvoicePresenter.Render(); InvoicePresenter.Print(); }
    void Preview(){ InvoicePresenter.Render(); }
    void Print(){ InvoicePresenter.Print(); }
}`),
		"checkout.cs": []byte("class Checkout { void Finish(){ InvoiceStore.Save(); } }"),
		"returns.cs":  []byte("class Returns { void Finish(){ InvoiceStore.Save(); } }"),
	})
	got, err := e.SearchOverview(t.Context(), wt, "invoices", 5)
	if err != nil || len(got) == 0 || got[0].Name != "InvoiceStore" {
		t.Errorf("a single file dominated the subject: %v, %v", qualNames(got), err)
	}
}

func TestOverviewOwnerExcludesNamespace(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"a.cs": []byte(`namespace Store.Invoices;
class Clock { public void Tick(){} }
class InvoiceLedger { public void Save(){} }
`),
	})
	nodes, err := overviewCandidates(t.Context(), e.st.DB, wt, []string{"invoices"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]topicMatch)
	for _, n := range nodes {
		got[n.result.Name] = n.match
	}
	if got["Tick"] != topicInPath || got["Save"] != topicInScope || got["InvoiceLedger"] != topicInName {
		t.Errorf("namespace and owner evidence conflated: %v", got)
	}
}

func TestOverviewTestExample(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"main.go": []byte("package shop\nfunc RenewSubscription() {}\n"),
		"main_test.go": []byte(`package shop
func TestFirst() {
    RenewSubscription()
    RenewSubscription()
}
func TestSecond() { RenewSubscription() }`),
	})
	got, err := e.SearchOverview(t.Context(), wt, "subscriptions", 5)
	if err != nil || len(got) != 1 {
		t.Fatalf("single candidate: %v, %v", qualNames(got), err)
	}
	example, count := got[0].OverviewTest()
	if count != 2 || example.QualifiedName != "TestFirst" || example.Path != "main_test.go" ||
		example.CallLine != 3 || !example.IsTest {
		t.Errorf("want one example from two distinct tests, got %d and %+v", count, example)
	}
	if _, count := (SearchResult{}).OverviewTest(); count != 0 {
		t.Errorf("a non-overview result must carry no example")
	}
}

func TestOverviewPlanIsIndependentOfPromptForm(t *testing.T) {
	for _, topic := range []string{"URLs", "HTTP headers", "database transactions", "SDKs", "credit card limits"} {
		question := "How do " + topic + " work?"
		implicit, ok := parseConcept(question).overviewPlan("/checkout", false)
		explicit, enabled := parseConcept(topic).overviewPlan("/checkout", true)
		if !ok || !enabled || !slices.Equal(explicit.words, implicit.words) || explicit.text != implicit.text ||
			explicit.question != implicit.question || explicit.intent != implicit.intent {
			t.Errorf("%s: inferred %+v, explicit %+v", topic, implicit, explicit)
		}
	}
	identifier, ok := parseConcept("CreditCardLimit").overviewPlan("/checkout", true)
	if !ok || !slices.Equal(identifier.words, []string{"credit", "card", "limit"}) {
		t.Errorf("lost identifier boundaries: %+v", identifier)
	}
}

func TestOverviewDocumentFallbackUsesTopic(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"index.go": []byte("package storage\n// Start a database transaction.\nfunc Begin() {}\n// Finish a database transaction.\nfunc End() {}\n"),
	})
	for _, limit := range []int{1, 5, 50} {
		explicit, err := e.SearchOverview(t.Context(), wt, "database transactions", limit)
		if err != nil || len(explicit) == 0 || explicit[0].OverviewMatch() {
			t.Fatalf("expected document fallback: %v %v", explicit, err)
		}
		implicit, err := e.Search(t.Context(), wt, "How do database transactions work?", "", "", limit)
		if err != nil || !slices.Equal(qualNames(implicit), qualNames(explicit)) || implicit[0].Score != explicit[0].Score {
			t.Errorf("fallback queries differed: %v vs %v, %v", implicit, explicit, err)
		}
	}
}

func TestOverviewSharedMethodIsLocalEvidenceOnly(t *testing.T) {
	subject := newOverviewNode(SearchResult{NodeID: "t", Kind: "struct", Name: "Queue", QualifiedName: "Queue", Language: "rust", Path: "lib.rs"}, topicExact)
	makeMethod := func(id, name, path, lang string) *overviewNode {
		return newOverviewNode(SearchResult{NodeID: id, Kind: "method", Name: name, QualifiedName: "Queue." + name, Language: lang, Path: path}, topicInScope)
	}
	nodes := []*overviewNode{
		subject,
		makeMethod("a", "describe", "lib.rs", "rust"),
		makeMethod("b", "next", "lib.rs", "rust"),
		makeMethod("c", "next", "alternate.rs", "rust"),
		makeMethod("d", "next", "alternate.rs", "rust"),
		makeMethod("e", "describe", "queue.go", "go"),
	}
	shared := sharedMethods(nodes, subject)
	if len(shared) != 1 || shared[nodes[2].key] != 1 {
		t.Errorf("counted overload or unrelated language: %v", shared)
	}
	page := selectOverview(nodes, 2)
	if len(page) != 2 || page[1].NodeID != "b" {
		t.Fatalf("want primary implementation of next, got %v", qualNames(page))
	}
	if _, ok := page[0].CallTo(page[1]); ok {
		t.Error("name agreement became a call")
	}
}
