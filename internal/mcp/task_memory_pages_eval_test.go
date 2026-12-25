//go:build retrieval_eval

package mcp

import (
	"encoding/json"
	"os"
	"testing"
)

// Export the same five default-mode collections at either revision.
// The reader receives only Question and Context, never the grade or ID.
func TestTaskMemoryPages(t *testing.T) {
	path := os.Getenv("RECARTO_EVAL_MEMORY_PAGES")
	if path == "" {
		t.Skip("set RECARTO_EVAL_MEMORY_PAGES to a new JSONL output file")
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := out.Close(); err != nil {
			t.Error(err)
		}
	})
	enc := json.NewEncoder(out)
	for _, suite := range []string{"implementations", "neighbors", "detail", "fields", "technical"} {
		t.Run(suite, func(t *testing.T) {
			a, cases := memoryTasksInMode(t, "agent_memory_"+suite+".tsv", "1")
			for i, q := range cases {
				page, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: q.task})
				if err != nil {
					t.Fatal(err)
				}
				checkBudget(t, page, page.BudgetUsed, 550)
				row := struct {
					Suite    string            `json:"suite"`
					Row      int               `json:"row"`
					Expected string            `json:"expected"`
					Question string            `json:"question"`
					Context  TaskContextOutput `json:"context"`
				}{suite, i + 1, q.id, q.task, page}
				if err := enc.Encode(row); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
