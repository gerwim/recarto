package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/mattn/go-isatty"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

func parseIndexFlags(w io.Writer, args []string) (force, helped bool, err error) {
	fs := flag.NewFlagSet("recarto index", flag.ContinueOnError)
	fs.SetOutput(w)
	f := fs.Bool("force", false, "check every source file by content, restore missing indexes and re-run full resolve")
	helped, err = parseFlags(fs, args)
	if helped || err != nil {
		return false, helped, err
	}
	if fs.NArg() != 0 {
		return false, false, fmt.Errorf("usage: recarto index [--force]")
	}
	return *f, false, nil
}

// Index reconciles the code graph for the current worktree and prints a summary.
// Progress is reported to stderr (an animated bar on a TTY, periodic plain lines
// otherwise) so the summary on stdout stays clean and machine-readable.
// --force checks content even when file metadata is unchanged, restores
// missing secondary indexes and re-runs a full resolve.
func Index(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	force, helped, err := parseIndexFlags(w, args)
	if helped || err != nil {
		return err
	}
	wt := a.Git.Worktree
	prog := newIndexProgress(os.Stderr, isatty.IsTerminal(os.Stderr.Fd()))
	opts := []graph.ReconcileOption{graph.WithProgress(prog)}
	if force {
		opts = append(opts, graph.WithForce())
	}
	if err := a.Graph.ReconcileIfStale(ctx, wt, graph.NewSource(wt), graph.IndexToken(ctx, wt),
		opts...); err != nil {
		return err
	}
	var files, nodes int
	// Read both counts in one snapshot, even during concurrent edits.
	err = a.Store.DB.QueryRowContext(ctx, `
SELECT (SELECT COUNT(*) FROM files WHERE worktree=?1),
       (SELECT COUNT(*) FROM nodes WHERE file_id IN (SELECT id FROM files WHERE worktree=?1))`, wt).Scan(&files, &nodes)
	if err != nil {
		return fmt.Errorf("read index counts: %w", err)
	}
	_, err = fmt.Fprintf(w, "indexed %d files, %d symbols (worktree %s)\n", files, nodes, wt)
	return err
}
