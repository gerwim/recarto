package memory

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

func TestRecallPlansAvoidActiveStatusScan(t *testing.T) {
	// Reproduce a memory-only store before graph indexing has populated
	// SQLite's planner statistics. Use the actual shortlist lengths.
	db := newTestStore(t).DB
	for _, tc := range []struct {
		query string
		ids   int
		key   string
	}{
		{textEvidenceSQL, 2 * defaultLimit, "(id=?)"},
		{contextVectorsSQL, contextWindow, "(id=?)"},
		{visiblePinsSQL, 0, "(kind=?)"},
	} {
		query := tc.query
		if tc.ids > 0 {
			query = fmt.Sprintf(query, strings.Repeat("?,", tc.ids-1)+"?")
		}
		args := make([]any, strings.Count(query, "?"))
		plan := strings.Join(storetest.Plan(t, db, query, args...), "\n")
		if strings.Contains(plan, "idx_memories_status") || !strings.Contains(plan, tc.key) {
			t.Errorf("expected a lookup by %s for %s:\n%s", tc.key, query, plan)
		}
	}
}
