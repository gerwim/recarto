package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/memory"
)

// Feedback dispatches `recarto feedback [list|show|resolve]`. It opens the global
// feedback store directly (no git/app resolution) so it works from anywhere,
// including outside a git repo.
func Feedback(ctx context.Context, w io.Writer, args []string) (rerr error) {
	if len(args) > 0 && isHelpToken(args[0]) {
		_, err := fmt.Fprintln(w, "usage: recarto feedback [list [--all] | show <id> | resolve <id> [--note \"...\"]]")
		return err
	}
	sub := "list"
	rest := args
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "list":
		fs := flag.NewFlagSet("feedback list", flag.ContinueOnError)
		fs.SetOutput(w)
		all := fs.Bool("all", false, "include resolved reports")
		if helped, err := parseFlags(fs, rest); err != nil || helped {
			return err
		}
		b, err := feedback.Open(clock.Real{})
		if err != nil {
			return err
		}
		defer func() { rerr = errors.Join(rerr, b.Close()) }()
		return feedbackListAll(ctx, b, w, *all)
	case "show":
		if len(rest) == 0 {
			return fmt.Errorf("feedback show: id required")
		}
		if isHelpToken(rest[0]) {
			_, err := fmt.Fprintln(w, "usage: recarto feedback show <id>")
			return err
		}
		b, err := feedback.Open(clock.Real{})
		if err != nil {
			return err
		}
		defer func() { rerr = errors.Join(rerr, b.Close()) }()
		return feedbackShow(ctx, b, w, rest)
	case "resolve":
		if len(rest) == 0 {
			return fmt.Errorf("feedback resolve: id required")
		}
		if isHelpToken(rest[0]) {
			_, err := fmt.Fprintln(w, "usage: recarto feedback resolve <id> [--note \"...\"]")
			return err
		}
		fs := flag.NewFlagSet("feedback resolve", flag.ContinueOnError)
		fs.SetOutput(w)
		note := fs.String("note", "", "resolution note")
		if helped, err := parseFlags(fs, rest[1:]); err != nil || helped {
			return err
		}
		b, err := feedback.Open(clock.Real{})
		if err != nil {
			return err
		}
		defer func() { rerr = errors.Join(rerr, b.Close()) }()
		return feedbackResolveNote(ctx, b, w, rest[0], *note)
	default:
		return fmt.Errorf("feedback: unknown subcommand %q (list|show|resolve)", sub)
	}
}

func feedbackListAll(ctx context.Context, b *feedback.Bundle, w io.Writer, all bool) error {
	recs, err := b.Engine.List(ctx, memory.ListFilter{Kind: memory.KindFeedback, IncludeResolved: all})
	if err != nil {
		return err
	}
	feedback.SortReports(recs)
	if len(recs) == 0 {
		_, err := fmt.Fprintln(w, "(no feedback)")
		return err
	}
	for _, r := range recs {
		sig, _ := r.Extra["signal_type"].(string)
		sev, _ := r.Extra["severity"].(string)
		line := fmt.Sprintf("• %s  [%s", r.ID, sig)
		if sev != "" {
			line += "/" + sev
		}
		line += fmt.Sprintf("]  ×%d  %s", r.ReinforcementCount+1, r.Title)
		if r.Status == "resolved" {
			line += "  (resolved)"
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
		if repos := sourceRepos(r); repos != "" {
			fmt.Fprintf(w, "    repos: %s\n", repos)
		}
	}
	return nil
}

func feedbackShow(ctx context.Context, b *feedback.Bundle, w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("feedback show: id required")
	}
	r, err := b.Engine.GetByID(ctx, args[0])
	if err != nil {
		return err
	}
	if r == nil || r.Kind != memory.KindFeedback {
		_, err := fmt.Fprintln(w, "(no such feedback)")
		return err
	}
	fmt.Fprintf(w, "id:        %s\n", r.ID)
	fmt.Fprintf(w, "status:    %s\n", r.Status)
	fmt.Fprintf(w, "occurrences: %d\n", r.ReinforcementCount+1)
	for _, k := range []string{"signal_type", "severity", "tool", "recarto_version", "source_repo_name", "repro", "suggested_fix", "resolution_note"} {
		if v, _ := r.Extra[k].(string); v != "" {
			fmt.Fprintf(w, "%s: %s\n", k, v)
		}
	}
	if repos := sourceRepos(r); repos != "" {
		fmt.Fprintf(w, "repos:     %s\n", repos)
	}
	fmt.Fprintf(w, "\n%s\n", r.Body)
	return nil
}

func feedbackResolveNote(ctx context.Context, b *feedback.Bundle, w io.Writer, id, note string) error {
	ok, err := b.Engine.ResolveFeedback(ctx, id, note)
	if err != nil {
		return err
	}
	if !ok {
		_, err := fmt.Fprintln(w, "(no active feedback with that id)")
		return err
	}
	fmt.Fprintf(w, "resolved %s\n", id)
	return nil
}

// sourceRepos extracts the comma-joined repo names from the record's repo: tag refs.
func sourceRepos(r *memory.Record) string {
	return strings.Join(feedback.SourceRepos(r), ", ")
}
