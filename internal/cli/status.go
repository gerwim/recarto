package cli

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
)

func parseStatusFlags(w io.Writer, args []string) (helped bool, err error) {
	fs := flag.NewFlagSet("recarto status", flag.ContinueOnError)
	fs.SetOutput(w)
	helped, err = parseFlags(fs, args)
	if helped || err != nil {
		return helped, err
	}
	if fs.NArg() != 0 {
		return false, fmt.Errorf("usage: recarto status")
	}
	return false, nil
}

// Status renders a single database snapshot. Release the reader before
// writing to a pipe or terminal that may block indefinitely.
func Status(ctx context.Context, a *app.App, w io.Writer) error {
	fi, err := os.Stat(a.Store.Path())
	if err != nil {
		return err
	}
	var report bytes.Buffer
	err = a.Store.ReadTx(ctx, func(c store.Conn) error {
		return writeStatus(ctx, c, a, &report, fi.Size())
	})
	if err != nil {
		return err
	}
	_, err = report.WriteTo(w)
	return err
}

func writeStatus(ctx context.Context, c store.Conn, a *app.App, w *bytes.Buffer, size int64) error {
	var worktrees int
	if err := c.QueryRowContext(ctx, `SELECT count(DISTINCT worktree) FROM files`).Scan(&worktrees); err != nil {
		return err
	}
	usage, err := memory.ReadUsage(ctx, c)
	if err != nil {
		return err
	}
	counters, err := ledger.CountersIn(ctx, c, "lifetime")
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "repo:     %s (%s)\n", a.Git.RepoName, a.Git.RepoID)
	fmt.Fprintf(w, "branch:   %s\n", a.Git.Branch)
	fmt.Fprintf(w, "worktree: %s\n", a.Git.Worktree)
	fmt.Fprintf(w, "store:    %s (%s)\n", a.Store.Path(), sizeText(size))
	fmt.Fprintf(w, "graph:    %d worktree(s) indexed\n", worktrees)
	fmt.Fprintln(w, "memories:")
	total := 0
	for _, kind := range slices.Sorted(maps.Keys(usage.Active)) {
		n := usage.Active[kind]
		fmt.Fprintf(w, "  %-14s %d\n", kind, n)
		total += n
	}
	fmt.Fprintf(w, "  %-14s %d\n", "total", total)

	fmt.Fprintln(w, "ledger (lifetime):")
	for _, m := range []string{
		"memories_recorded", "memories_recalled", "recall_tokens_injected",
		"recall_misses", "reads", "repeated_reads_blocked",
		"repeated_augments_blocked", "large_reads_nudged", "graph_index_runs", "graph_queries",
	} {
		fmt.Fprintf(w, "  %-24s %d\n", m, counters[m])
	}
	fmt.Fprintf(w, "  %-24s %d (estimated from snippets vs full files)\n", "graph_tokens_saved", counters["graph_tokens_saved"])
	fmt.Fprintln(w, "compaction:")
	fmt.Fprintf(w, "  %-14s %d\n", "epoch", usage.Epoch)
	fmt.Fprintf(w, "  %-14s %d\n", "archived", usage.Archived)
	fmt.Fprintf(w, "  %-14s %d / %d\n", "live tokens", usage.LiveTokens, memory.DefaultBudgetTokens)
	fmt.Fprintln(w, "ledger (compaction):")
	for _, m := range []string{"compactions", "memories_archived", "memories_deduped", "memories_gc"} {
		fmt.Fprintf(w, "  %-24s %d\n", m, counters[m])
	}
	fmt.Fprintln(w, "sync:")
	if a.Sync == nil {
		fmt.Fprintln(w, "  disabled (set RECARTO_SYNC_URL/RECARTO_SYNC_KEY; repo needs a root commit or RECARTO_SYNC_REPO)")
		return nil
	}
	var cursor string
	var pending, pendingTombs int
	if err := c.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT value FROM meta WHERE key='sync_cursor'),'0'),
		(SELECT count(*) FROM memory_sync_outbox),
		(SELECT count(*) FROM memory_tombstones WHERE pushed=0)`).Scan(&cursor, &pending, &pendingTombs); err != nil {
		return err
	}
	fmt.Fprintf(w, "  %-24s %s\n", "repo key", a.Sync.RepoKeyValue())
	fmt.Fprintf(w, "  %-24s %s\n", "cursor", cursor)
	fmt.Fprintf(w, "  %-24s %d\n", "pending push", pending)
	fmt.Fprintf(w, "  %-24s %d\n", "pending tombstones", pendingTombs)
	return nil
}
