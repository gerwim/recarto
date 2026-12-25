package cli

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/memory"
)

type rememberFlags struct {
	kind        memory.Kind
	title       string
	body        string
	files       string
	symbols     string
	tags        string
	pin         bool
	global      bool
	allowSecret bool
}

func newRememberFlagSet(w io.Writer) (*flag.FlagSet, *rememberFlags) {
	rf := &rememberFlags{}
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.StringVar(&rf.title, "title", "", "short title")
	fs.StringVar(&rf.body, "body", "", "full content (required)")
	fs.StringVar(&rf.files, "files", "", "comma-separated file refs")
	fs.StringVar(&rf.symbols, "symbols", "", "comma-separated symbol refs")
	fs.StringVar(&rf.tags, "tags", "", "comma-separated tag refs")
	fs.BoolVar(&rf.pin, "pin", false, "pin (never evicted)")
	fs.BoolVar(&rf.global, "global", false, "store repo-global (not branch-scoped)")
	fs.BoolVar(&rf.allowSecret, "allow-secret", false, "allow content that looks like a secret")
	return fs, rf
}

func parseRememberFlags(w io.Writer, args []string) (rf rememberFlags, helped bool, err error) {
	if len(args) == 0 {
		return rememberFlags{}, false, fmt.Errorf("remember: kind required (preference|learning|decision|do_not_repeat|bug|todo)")
	}
	fs, parsed := newRememberFlagSet(w)
	if isHelpToken(args[0]) {
		_, _ = fmt.Fprintln(w, "Usage of remember: recarto remember <preference|learning|decision|do_not_repeat|bug|todo> --body \"...\" [flags]")
		fs.PrintDefaults()
		return rememberFlags{}, true, nil
	}
	kind := memory.Kind(args[0])
	if !kind.Valid() {
		return rememberFlags{}, false, fmt.Errorf("remember: invalid kind %q", args[0])
	}
	helped, err = parseFlags(fs, args[1:])
	if err != nil || helped {
		return rememberFlags{}, helped, err
	}
	if parsed.body == "" {
		return rememberFlags{}, false, fmt.Errorf("remember: --body is required")
	}
	parsed.kind = kind
	return *parsed, false, nil
}

// Remember records a memory of the given kind from CLI flags:
//
//	recarto remember <kind> --body "..." [--title ...] [--files a,b] [--symbols ...]
//	                        [--tags ...] [--pin] [--global]
func Remember(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	rf, helped, err := parseRememberFlags(w, args)
	if helped || err != nil {
		return err
	}

	id, reinforced, conflicts, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:        rf.kind,
		Title:       rf.title,
		Body:        rf.body,
		Refs:        refsFromFlags(a.Git.Worktree, rf.files, rf.symbols, rf.tags),
		Branch:      branchFor(a, rf.global),
		Worktree:    a.Git.Worktree,
		Author:      "cli",
		Source:      "cli",
		Pinned:      rf.pin,
		AllowSecret: rf.allowSecret,
	})
	if err != nil {
		return err
	}
	verb := "recorded"
	if reinforced {
		verb = "reinforced"
	}
	fmt.Fprintf(w, "%s %s %s\n", verb, rf.kind, id)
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
