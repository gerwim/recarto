//go:build retrieval_eval

package mcp

import "testing"

// Reuse the original questions in all modes. The keyword test substitutes
// exact titles and therefore measures a different retrieval problem.
func TestTaskMemoryPairModes(t *testing.T) {
	for _, mode := range []string{"1", "fast", "0"} {
		t.Run(mode, func(t *testing.T) {
			for _, file := range []string{"agent_memory_implementations.tsv", "agent_memory_neighbors.tsv", "agent_memory_detail.tsv", "agent_memory_fields.tsv", "agent_memory_technical.tsv"} {
				t.Run(file, func(t *testing.T) {
					a, cases := memoryTasksInMode(t, file, mode)
					got := evaluateTaskMemories(t, a, cases)
					if got.positive == 0 || got.positive != got.nearby {
						t.Fatalf("unpaired fixture: %+v", got)
					}
				})
			}
		})
	}
}
