package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/remotesync"
)

func parseSyncFlags(w io.Writer, args []string) (pull, push, full, helped bool, err error) {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(w)
	pPull := fs.Bool("pull", false, "pull only")
	pPush := fs.Bool("push", false, "push only")
	pFull := fs.Bool("full", false, "reset the local pull cursor first, forcing a full re-pull")
	helped, err = parseFlags(fs, args)
	if helped || err != nil {
		return false, false, false, helped, err
	}
	return *pPull, *pPush, *pFull, false, nil
}

// Sync runs a manual pull and/or push against the configured HTTP memory-sync
// server. With neither --pull nor --push given, it does both (the same
// pull-then-push order the session-start/Stop hooks use). It covers every
// configured store: the repo store, every served extra repo (RECARTO_REPOS),
// and — when RECARTO_WORKSPACE is set — the cross-repo workspace store, so the
// manual/debug tool converges exactly what the hooks do. A non-git directory
// has no repo key but can still sync its extra-repo and workspace stores.
func Sync(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	pull, push, full, helped, err := parseSyncFlags(w, args)
	if helped || err != nil {
		return err
	}

	type target struct {
		label string
		s     *remotesync.Syncer
	}
	var targets []target
	if a.Sync != nil {
		targets = append(targets, target{"repo", a.Sync})
	}
	for _, rc := range a.Repos {
		if rc.Sync != nil {
			targets = append(targets, target{"repo " + rc.Git.RepoName, rc.Sync})
		}
	}
	if a.Workspace != nil && a.Workspace.Sync != nil {
		targets = append(targets, target{"workspace " + a.Workspace.Name, a.Workspace.Sync})
	}
	if !a.Features.On(features.Sync) {
		fmt.Fprintln(w, "sync: off (recarto config enable sync turns it on)")
		return nil
	}

	doPull, doPush := pull, push
	if !doPull && !doPush {
		doPull, doPush = true, true
	}
	doIssues := doPush && a.CanSyncIssues()
	if len(targets) == 0 && !doIssues {
		fmt.Fprintln(w, "sync: not configured (set RECARTO_SYNC_URL and RECARTO_SYNC_KEY; "+
			"this repo also needs a resolvable root commit, or RECARTO_SYNC_REPO)")
		return nil
	}

	for _, t := range targets {
		fmt.Fprintf(w, "sync: %s key %s\n", t.label, t.s.RepoKeyValue())
		if full {
			if err := t.s.ResetCursor(ctx); err != nil {
				return err
			}
			fmt.Fprintf(w, "sync: %s cursor reset; next pull reconciles from scratch\n", t.label)
		}
		if doPull {
			if err := t.s.Pull(ctx); err != nil {
				return fmt.Errorf("%s pull: %w", t.label, err)
			}
			fmt.Fprintf(w, "%s pull: ok\n", t.label)
		}
		if doPush {
			if err := t.s.Push(ctx); err != nil {
				return fmt.Errorf("%s push: %w", t.label, err)
			}
			fmt.Fprintf(w, "%s push: ok\n", t.label)
		}
	}
	if doIssues {
		n, err := a.IssueSync.FlushPending(ctx)
		if err != nil {
			if n > 0 {
				if _, werr := fmt.Fprintf(w, "issues push: %d delivered\n", n); werr != nil {
					return errors.Join(fmt.Errorf("issues push: %w", err), werr)
				}
			}
			return fmt.Errorf("issues push: %w", err)
		}
		if _, err := fmt.Fprintf(w, "issues push: ok (%d delivered)\n", n); err != nil {
			return err
		}
	}
	return nil
}
