package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/memory"
)

type compactFlags struct {
	force    bool
	dry      bool
	budget   int
	vacuum   bool
	clusters bool
	minSim   float64
}

func parseCompactFlags(w io.Writer, args []string) (cf compactFlags, helped bool, err error) {
	fs := flag.NewFlagSet("compact", flag.ContinueOnError)
	fs.SetOutput(w)
	force := fs.Bool("force", false, "ignore the once-per-interval gate")
	dry := fs.Bool("dry-run", false, "report planned changes without writing")
	budget := fs.Int("budget-tokens", 0, "live-set token budget (0 = default)")
	vacuum := fs.Bool("vacuum", false, "after compaction, optimize the FTS indexes, then VACUUM the store so freed pages return to the OS (rewrites the file; needs comparable free disk)")
	clusters := fs.Bool("clusters", false, "report merge-candidate clusters without modifying the store")
	minSim := fs.Float64("min-sim", memory.DefaultClusterMinSim, "minimum cosine similarity for semantic clustering in (0, 1]")
	helped, err = parseFlags(fs, args)
	if helped || err != nil {
		return compactFlags{}, helped, err
	}
	if math.IsNaN(*minSim) || math.IsInf(*minSim, 0) || *minSim <= 0 || *minSim > 1 {
		return compactFlags{}, false, fmt.Errorf("compact: --min-sim must be in (0, 1] (got %v)", *minSim)
	}
	return compactFlags{
		force:    *force,
		dry:      *dry,
		budget:   *budget,
		vacuum:   *vacuum,
		clusters: *clusters,
		minSim:   *minSim,
	}, false, nil
}

// Compact runs a compaction/decay pass over this repo's memory store.
func Compact(ctx context.Context, a *app.App, w io.Writer, args []string) (rerr error) {
	cf, helped, err := parseCompactFlags(w, args)
	if helped || err != nil {
		return err
	}
	if cf.clusters {
		return compactClusters(ctx, a, w, cf.minSim)
	}

	// Graph-side GC runs regardless of the memory gate: a deleted or unused git
	// worktree keeps its entire graph copy (often the bulk of the store) until swept.
	wts, err := a.PrunableWorktrees(ctx)
	// A bad days value must not stop the sweep of deleted worktrees or the memory
	// pass, so it is reported after both.
	defer func() { rerr = errors.Join(rerr, wts.DaysErr) }()
	if err != nil {
		return err
	}
	if cf.dry {
		if len(wts.Dead) > 0 {
			if _, err := fmt.Fprintf(w, "[dry-run] would prune %d dead worktree(s): %v\n", len(wts.Dead), wts.Dead); err != nil {
				return err
			}
		}
		if len(wts.Unused) > 0 {
			if _, err := fmt.Fprintf(w, "[dry-run] would prune %d worktree(s) not used for more than %d days:\n", len(wts.Unused), wts.Days); err != nil {
				return err
			}
			for _, u := range wts.Unused {
				if _, err := fmt.Fprintf(w, "  %s  last used %s\n", u.Worktree, u.LastUsed.Format("2006-01-02 15:04")); err != nil {
					return err
				}
			}
		}
	} else {
		n, err := a.PruneWorktrees(ctx, wts)
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err := fmt.Fprintf(w, "worktrees pruned: %d (add --vacuum to return the space to the OS)\n", n); err != nil {
				return err
			}
		}
	}
	rep, memErr := a.Engine.Compact(ctx, memory.CompactOptions{
		Force: cf.force, DryRun: cf.dry, BudgetTokens: cf.budget, SyncEnabled: a.Sync != nil,
	})
	if memErr == nil {
		if err := writeCompactReport(w, rep, cf.dry); err != nil {
			return err
		}
	}
	if cf.vacuum && !cf.dry {
		// Run last so pages freed by the prune and memory pass are returned too.
		// The prune alone can free most of the store, so reclaim even when the
		// memory pass is skipped or fails.
		if err := reclaimSpace(ctx, a, w); err != nil {
			return errors.Join(memErr, err)
		}
	}
	return memErr
}

func writeCompactReport(w io.Writer, rep memory.CompactReport, dry bool) error {
	if !rep.Ran {
		_, err := fmt.Fprintln(w, "compaction skipped (ran recently; use --force to override)")
		return err
	}
	p := ""
	if dry {
		p = "[dry-run] "
	}
	_, err := fmt.Fprintf(w,
		"%sepoch:        %d\n%ssuperseded:   %d gc'd\n%sarchived:     %d\n%sdeduped:      %d\n%sarchive gc:   %d\n%slive tokens:  %d -> %d (budget %d)\n",
		p, rep.Epoch, p, rep.SupersededGCd, p, rep.Archived, p, rep.Deduped, p, rep.ArchiveGCd,
		p, rep.LiveTokensBefore, rep.LiveTokensAfter, rep.Budget)
	return err
}

func reclaimSpace(ctx context.Context, a *app.App, w io.Writer) error {
	// Incremental writes leave FTS5 segments and delete markers; optimize merges
	// them, then VACUUM returns the freed pages to the OS.
	tables, err := a.Store.OptimizeFTS(ctx)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "fts optimized: %d index(es)\n", len(tables)); err != nil {
		return err
	}
	if _, err := a.Store.DB.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	// VACUUM is committed; if this checkpoint cannot finish now, a later one can truncate the WAL.
	_ = a.Store.Checkpoint(ctx)
	_, err = fmt.Fprintln(w, "vacuumed: freed pages returned to the OS")
	return err
}

func compactClusters(ctx context.Context, a *app.App, w io.Writer, minSim float64) error {
	rep, err := a.Engine.DiscoverClusters(ctx, memory.ClusterOptions{MinSim: minSim})
	if err != nil {
		return err
	}
	clusters := rep.Clusters
	semEnabled := rep.SemanticEnabled
	if a.Workspace != nil && a.Workspace.Engine != nil {
		wsRep, err := a.Workspace.Engine.DiscoverClusters(ctx, memory.ClusterOptions{MinSim: minSim})
		if err != nil {
			return err
		}
		semEnabled = semEnabled || wsRep.SemanticEnabled
		for i := range wsRep.Clusters {
			wsRep.Clusters[i].Scope = "workspace"
		}
		clusters = append(clusters, wsRep.Clusters...)
		memory.SortClusters(clusters)
	}
	return writeClusterReport(w, clusters, semEnabled)
}

func writeClusterReport(w io.Writer, clusters []memory.MemoryCluster, semEnabled bool) error {
	if !semEnabled {
		if _, err := fmt.Fprintln(w, "Note: semantic-recall is off; clustering by shared file/symbol refs only."); err != nil {
			return err
		}
	}
	if len(clusters) == 0 {
		_, err := fmt.Fprintln(w, "No merge-candidate clusters found.")
		return err
	}
	if _, err := fmt.Fprintf(w, "Found %d merge-candidate cluster(s):\n", len(clusters)); err != nil {
		return err
	}
	for i, c := range clusters {
		scopeLabel := "global"
		if c.Scope == "workspace" {
			scopeLabel = "scope: workspace"
		} else if c.Branch != "" {
			scopeLabel = "branch: " + c.Branch
		}
		simPart := ""
		if c.HasSimilarity {
			simPart = fmt.Sprintf(", max_sim: %.2f", c.MaxSimilarity)
		}
		if _, err := fmt.Fprintf(w, "\nCluster %d [%s, %s] — %d memories, est. savings: %d tokens%s\n",
			i+1, c.Kind, scopeLabel, len(c.Members), c.EstimatedSavings, simPart); err != nil {
			return err
		}
		if len(c.SharedRefs) > 0 {
			refs := make([]string, len(c.SharedRefs))
			for j, r := range c.SharedRefs {
				refs[j] = string(r.Type) + ":" + r.Value
			}
			if _, err := fmt.Fprintf(w, "  shared refs: %s\n", strings.Join(refs, ", ")); err != nil {
				return err
			}
		}
		for _, m := range c.Members {
			title := m.Title
			if title == "" {
				title = "(untitled)"
			}
			pinned := ""
			if m.Pinned {
				pinned = " [pinned]"
			}
			if _, err := fmt.Fprintf(w, "  - %s [%s] %q (votes +%d/-%d/~%d, disputes %d, %d tok)%s\n",
				m.ID, ids.Short(m.ID), title,
				m.UpvoteCount, m.DownvoteCount, m.NoiseCount, m.ActiveDisputeCount, m.Tokens, pinned); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintln(w, "\nConsolidate a cluster with record_memory(supersedes_ids=[...]).")
	return err
}
