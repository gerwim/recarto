package graph

import (
	"context"
	"sync/atomic"
	"time"
)

// A search started during the status check can be discarded. Charge
// the query ledger only after the check accepts the result.
type pendingSearchKey struct{}

func (e *Engine) countSearch(ctx context.Context) {
	if n, ok := ctx.Value(pendingSearchKey{}).(*atomic.Int64); ok {
		n.Add(1)
		return
	}
	_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
}

// Even usage counters written by another client invalidate a search.
// In a busy store run status first for a few seconds. This never skips
// a freshness check and retains neither a token nor a query.
const searchBackoff = 5 * time.Second

// CheckAndSearch overlaps Git status with a read-only task search of a
// completed graph. It returns true only for the same worktree token and
// an unchanged store. On false, discard the results and search normally
// after the usual bounded refresh. No read transaction spans Git status.
func (e *Engine) CheckAndSearch(ctx context.Context, wt string, wait time.Duration, search func(context.Context) error) (Freshness, bool) {
	var token string
	var checked, current bool
	var queries atomic.Int64
	// The optional embedding tier can write during a search. Only
	// speculate with the read-only local ranking pipeline.
	eligible := e.emb == nil && e.clk.Now().UnixMilli() >= e.searchAfter.Load()
	stable := eligible && e.st.StableRead(ctx, func() {
		before, err := readIndexState(ctx, e.st.DB, wt)
		if err != nil || !before.finished() || before.needsDocuments() {
			return
		}
		lookup, cancel := context.WithCancel(ctx)
		defer cancel()
		status := make(chan string, 1)
		go func() {
			got := WorktreeToken(ctx, wt, "")
			if got != before.token {
				cancel()
			}
			status <- got
		}()
		err = search(context.WithValue(lookup, pendingSearchKey{}, &queries))
		token, checked = <-status, true
		current = err == nil && ctx.Err() == nil && token == before.token
	})
	if stable && current {
		_ = e.NoteUsed(ctx, wt)
		if n := queries.Load(); n > 0 {
			_ = e.led.Incr(ctx, "lifetime", "graph_queries", n)
		}
		return Freshness{State: Fresh}, true
	}
	if eligible && !stable && ctx.Err() == nil {
		e.searchAfter.Store(e.clk.Now().Add(searchBackoff).UnixMilli())
	}
	if (!stable || !checked) && ctx.Err() == nil {
		// A writer may have published another checkout state during
		// the search. Never stamp the refresh with an obsolete token.
		token = WorktreeToken(ctx, wt, "")
	}
	if err := ctx.Err(); err != nil {
		// A cancelled query should not launch a detached refresh.
		return Freshness{State: Refreshing, Detail: err.Error()}, false
	}
	return e.EnsureFresh(ctx, wt, NewSource(wt), token, wait), false
}
