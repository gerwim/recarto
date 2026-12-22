package graph

import (
	"context"
	"math"
	"testing"
)

func TestSearchPrefersLiteralSpellingBeforePageLimit(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "one.go", `package p
type Worker struct{}
func (Worker) Run() {}
func (Worker) run() {}
func Is() {}
func (Worker) IsReady() bool { return true }
`)
	for query, want := range map[string]string{
		"Worker.run":    "Worker.run",
		"Worker::Run()": "Worker.Run",
		"run":           "Worker.run",
		"Is":            "Is",
	} {
		got, err := e.Search(context.Background(), "/wt", query, "", "", 1)
		if err != nil || len(got) != 1 || got[0].QualifiedName != want {
			t.Errorf("Search(%q) = %v, %v, want %s", query, qualNames(got), err, want)
		}
	}
}

func TestSearchScopedExactAndGuidedNames(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	indexGo(t, e, "Widget.cs", `namespace Acme;
class Jobs { public void Process() {} }
class Worker { public void Process() {} }`)
	for _, guided := range []bool{false, true} {
		query := "Worker::Process"
		var candidates []string
		if guided {
			query, candidates = "perform a task", []string{"worker::process"}
		}
		got, err := e.SearchGuided(ctx, "/wt", query, candidates, "method", "csharp", 1)
		if err != nil || len(got) != 1 || got[0].QualifiedName != "Acme.Worker.Process" {
			t.Errorf("SearchGuided(%q, %v) = %v, %v", query, candidates, qualNames(got), err)
		}
		for _, filter := range [][3]string{{"/wt", "function", ""}, {"/wt", "", "go"}, {"/other", "", ""}} {
			got, err := e.SearchGuided(ctx, filter[0], query, candidates, filter[1], filter[2], math.MaxInt)
			if err != nil || len(got) != 0 {
				t.Errorf("SearchGuided(%q, %v) ignored scope %v: %v, %v", query, candidates, filter, qualNames(got), err)
			}
		}
	}
}

func TestSearchGuidedUnicodeCandidate(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "entry.go", "package catalog\nfunc Übernehmen() {}\n")
	got, err := e.lookup(context.Background(), "/wt", nameLookup{names: []string{"übernehmen"}, suffixes: true, fold: true}, 1)
	if err != nil || len(got) != 1 || got[0].Name != "Übernehmen" {
		t.Errorf("folded lookup = %v, %v", resultNames(got), err)
	}
}
