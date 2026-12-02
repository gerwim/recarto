package cli

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/memory"
)

// Remember records a memory of the given kind from CLI flags:
//
//	recarto remember <kind> --body "..." [--title ...] [--files a,b] [--symbols ...]
//	                        [--tags ...] [--pin] [--global]
func Remember(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("remember: kind required (preference|learning|decision|do_not_repeat|bug|todo)")
	}
	kind := memory.Kind(args[0])
	if !kind.Valid() {
		return fmt.Errorf("remember: invalid kind %q", args[0])
	}

	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	fs.SetOutput(w)
	title := fs.String("title", "", "short title")
	body := fs.String("body", "", "full content (required)")
	files := fs.String("files", "", "comma-separated file refs")
	symbols := fs.String("symbols", "", "comma-separated symbol refs")
	tags := fs.String("tags", "", "comma-separated tag refs")
	pin := fs.Bool("pin", false, "pin (never evicted)")
	global := fs.Bool("global", false, "store repo-global (not branch-scoped)")
	allowSecret := fs.Bool("allow-secret", false, "allow content that looks like a secret")
	if helped, err := parseFlags(fs, args[1:]); err != nil || helped {
		return err
	}
	if *body == "" {
		return fmt.Errorf("remember: --body is required")
	}

	id, reinforced, conflicts, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:        kind,
		Title:       *title,
		Body:        *body,
		Refs:        refsFromFlags(a.Git.Worktree, *files, *symbols, *tags),
		Branch:      branchFor(a, *global),
		Worktree:    a.Git.Worktree,
		Author:      "cli",
		Source:      "cli",
		Pinned:      *pin,
		AllowSecret: *allowSecret,
	})
	if err != nil {
		return err
	}
	verb := "recorded"
	if reinforced {
		verb = "reinforced"
	}
	fmt.Fprintf(w, "%s %s %s\n", verb, kind, id)
	for i, c := range conflicts {
		if i == 0 {
			if _, err := fmt.Fprintln(w, "may contradict existing memories — review:"); err != nil {
				return err
			}
		}
		title := c.Title
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(w, "• %s  %q (%s): %s\n", c.ID, title, c.Reason, c.Snippet)
	}
	if len(conflicts) > 0 {
		_, err := fmt.Fprintln(w, "(if superseded: recarto forget <id>)")
		return err
	}
	return nil
}
