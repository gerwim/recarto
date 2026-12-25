package graph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestParseConcept(t *testing.T) {
	got := parseConcept("Can you please show me where we calculate the HTTPRequest timeout, in http_request?")
	if !got.question || !slices.Equal(got.words, []string{"calculate", "http", "request", "timeout"}) {
		t.Errorf("unexpected terms: %+v", got)
	}
	if q := parseConcept("alternative slot"); q.question || len(q.words) != 2 {
		t.Errorf("short keywords: %+v", q)
	}
	if q := parseConcept("can you please help me?"); len(q.words) != 0 {
		t.Errorf("polite filler: %+v", q)
	}
	var text strings.Builder
	for i := range 50 {
		fmt.Fprintf(&text, "word%03d ", i)
	}
	if q := parseConcept(text.String()); len(q.words) != maxConceptTerms {
		t.Errorf("long request: %d terms, want %d", len(q.words), maxConceptTerms)
	}
}

func TestConceptKeepsTopicAfterLongInstructions(t *testing.T) {
	const prompt = "I need help with the current implementation. Please review the whole project. " +
		"Which tests cover repeated invoice charges? Please include the relevant source lines."
	got := parseConcept(prompt)
	if !got.question || got.intent != testSearch || !slices.Equal(got.words, []string{"repeated", "invoice", "charges"}) {
		t.Errorf("unexpected intent or terms: %+v", got)
	}
}

func TestConceptSearchUsesDeclarationLocationAndDocs(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "store/inventory.go", `package store

// Releases expired reservations after their grace period.
func Sweep(warehouseID string) {}
func Other() {}
`)
	indexGo(t, e, "reports.go", `package store

// Calculates the shipping time for products in stock.
func Report() {}
func Reservations() {}
`)
	indexGo(t, e, "accounts.py", "def commit():\n    \"\"\"Settle a customer's outstanding balance.\"\"\"\n    pass\n")
	indexGo(t, e, "src/worker.rs", "/// Blocks incoming connections until the cache is ready.\npub fn gate() {}\n")
	indexGo(t, e, "Worker.cs", "namespace Core;\nclass Jobs {\n    /// Enqueues an asynchronous email notification.\n    public void Dispatch() {}\n}\n")
	tests := []struct{ query, lang, want string }{
		{"Where do we release expired reservations?", "go", "Sweep"},
		{"inventory warehouse", "go", "Sweep"},
		{"Where do we calculate the shipping time?", "go", "Report"},
		{"How does a customer settle an outstanding balance?", "python", "commit"},
		{"Where do we block incoming connections until the cache is ready?", "rust", "gate"},
		{"Which method enqueues an asynchronous email notification?", "csharp", "Dispatch"},
	}
	for _, tc := range tests {
		t.Run(tc.lang+"/"+tc.want, func(t *testing.T) {
			got, err := e.Search(t.Context(), "/wt", tc.query, "", tc.lang, 5)
			if err != nil || len(got) == 0 || got[0].Name != tc.want {
				t.Errorf("Search(%q) = %v, %v, want %s first", tc.query, qualNames(got), err, tc.want)
			}
		})
	}
	// The richer fields must not cause a plain name lookup to return a
	// declaration merely mentioning the word.
	got, err := e.Search(t.Context(), "/wt", "warehouse", "", "", 5)
	if err != nil || len(got) != 0 {
		t.Errorf("plain identifier matched a parameter: %v, %v", qualNames(got), err)
	}
}

func TestConceptSearchRequiresEvidenceForQuestions(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "operations.go", `package operations
func CalculateOffset() {}
func RotateLogs() {}
func InvoiceNumber() string { return "" }
func DisplayName() string { return "" }
func Screen() {}
`)
	for _, q := range []string{
		"Where do we calculate the price of an airline ticket?",
		"How do I rotate the lunar satellite around a planet?",
		"Which routine converts a shopping cart into an invoice?",
		"Can you please help me?",
	} {
		got, err := e.Search(t.Context(), "/wt", q, "", "", 5)
		if err != nil || len(got) != 0 {
			t.Errorf("unrelated %q returned %v, %v", q, qualNames(got), err)
		}
	}
}

func TestConceptSearchFiltersBeforeRanking(t *testing.T) {
	e := newTestEngine(t)
	// More equally ranked hits than can fit in the reranking window,
	// with the wanted path inserted last. One-letter path components
	// are excluded from the location field so every document is equal.
	for i := 2 * conceptWindow; i >= 0; i-- {
		indexGo(t, e, fmt.Sprintf("%c/%c/inventory.go", 'a'+i/26, 'a'+i%26), "package p\nfunc LoadInventory() {}\n")
	}
	indexGo(t, e, "other.py", "def refresh():\n    \"\"\"Load warehouse inventory.\"\"\"\n    pass\n")
	ctx := t.Context()
	got, err := e.Search(ctx, "/wt", "load inventory", "", "go", 3)
	if err != nil || len(got) != 3 || got[0].Path != "a/a/inventory.go" || got[2].Path != "a/c/inventory.go" {
		t.Fatalf("unstable cutoff: %v, %v", resultPaths(got), err)
	}
	got, err = e.Search(ctx, "/wt", "load inventory", "function", "python", 1)
	if err != nil || len(got) != 1 || got[0].Name != "refresh" {
		t.Fatalf("language filter: %v, %v", qualNames(got), err)
	}
	got, err = e.Search(ctx, "/wt", "load inventory", "class", "", 1)
	if err != nil || len(got) != 0 {
		t.Fatalf("kind filter: %v, %v", qualNames(got), err)
	}
	got, err = e.Search(ctx, "/other", "load inventory", "", "", 1)
	if err != nil || len(got) != 0 {
		t.Fatalf("worktree filter: %v, %v", qualNames(got), err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.Search(cancelled, "/wt", "load inventory", "", "", 10); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled search: %v", err)
	}
}

func TestConceptSearchWithoutModel(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e := newTestEngine(t)
	indexGo(t, e, "sandbox.go", "package boot\nfunc SetupEnv() {}\nfunc SetupLogger() {}\n")
	got, err := e.Search(t.Context(), "/wt", "Where is the environment setup for the sandbox?", "", "", 2)
	if err != nil || len(got) == 0 || got[0].Name != "SetupEnv" {
		t.Fatalf("abbreviation match without model: %v, %v", qualNames(got), err)
	}
}

func TestSearchInFilesChecksOwnerBetweenBounds(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "a.go", "package shop\nfunc ReserveInventory() {}\n")
	indexGo(t, e, "between.go", "package shop\nfunc ReserveInventoryWithDiscount() {}\n")
	indexGo(t, e, "z.go", "package shop\nfunc ReserveInventoryWithPrice() {}\n")
	got, err := e.SearchInFiles(t.Context(), "/wt", "Reserve inventory in a.go and z.go", []string{"a.go", "z.go"}, 10)
	if err != nil || len(got) != 2 || slices.Contains(resultPaths(got), "between.go") {
		t.Fatalf("scope: %v, %v", resultPaths(got), err)
	}
	for _, paths := range [][]string{nil, {"missing.go"}} {
		got, err := e.SearchInFiles(t.Context(), "/wt", "reserve inventory", paths, 5)
		if err != nil || len(got) != 0 {
			t.Errorf("%v broadened to %v, %v", paths, resultPaths(got), err)
		}
	}
}
