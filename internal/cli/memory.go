package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/export"
	"github.com/gerwim/recarto/internal/memory"
)

var osHostname = os.Hostname

func cliSessionID(clk clock.Clock) (string, error) {
	host, err := osHostname()
	if err != nil {
		return "", fmt.Errorf("memory rate: resolve hostname: %w", err)
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "", fmt.Errorf("memory rate: hostname is empty")
	}
	day := clk.Now().UTC().Format("2006-01-02")
	return fmt.Sprintf("cli:%s:%s", host, day), nil
}

// Memory dispatches `memory <show|rate|disputed>`.
func Memory(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("memory: subcommand required (show|rate|disputed)")
	}
	if isHelpToken(args[0]) {
		_, err := fmt.Fprintln(w, "usage: recarto memory <show|rate|disputed> [flags]")
		return err
	}
	switch args[0] {
	case "show":
		return memoryShow(ctx, a, w, args[1:])
	case "rate":
		return memoryRate(ctx, a, w, args[1:])
	case "disputed":
		return memoryDisputed(ctx, a, w, args[1:])
	default:
		return fmt.Errorf("memory: unknown subcommand %q (show|rate|disputed)", args[0])
	}
}

func parseMemoryShowFlags(w io.Writer, args []string) (branch string, helped bool, err error) {
	fs := flag.NewFlagSet("memory show", flag.ContinueOnError)
	fs.SetOutput(w)
	b := fs.String("branch", "", "limit to a branch (default: all branches)")
	helped, err = parseFlags(fs, args)
	if err != nil || helped {
		return "", helped, err
	}
	return *b, false, nil
}

func parseMemoryDisputedFlags(w io.Writer, args []string) (includeDrifted, helped bool, err error) {
	fs := flag.NewFlagSet("memory disputed", flag.ContinueOnError)
	fs.SetOutput(w)
	inc := fs.Bool("include-drifted", false, "include active memories whose anchored code has drifted")
	helped, err = parseFlags(fs, args)
	if err != nil || helped {
		return false, helped, err
	}
	return *inc, false, nil
}

func checkMemoryArgs(w io.Writer, args []string) (helped bool, err error) {
	if len(args) == 0 {
		return false, fmt.Errorf("memory: subcommand required (show|rate|disputed)")
	}
	if isHelpToken(args[0]) {
		_, err := fmt.Fprintln(w, "usage: recarto memory <show|rate|disputed> [flags]")
		return true, err
	}
	switch args[0] {
	case "show":
		_, helped, err = parseMemoryShowFlags(w, args[1:])
		return helped, err
	case "disputed":
		_, helped, err = parseMemoryDisputedFlags(w, args[1:])
		return helped, err
	case "rate":
		_, _, _, _, helped, err = parseValidatedRateArgs(w, args[1:])
		return helped, err
	default:
		return false, fmt.Errorf("memory: unknown subcommand %q (show|rate|disputed)", args[0])
	}
}

func memoryShow(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	branch, helped, err := parseMemoryShowFlags(w, args)
	if err != nil || helped {
		return err
	}

	recs, err := a.Engine.List(ctx, memory.ListFilter{Branch: branch})
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(w, export.Render(a.Git.RepoName, recs))
	return err
}

func parseRateArgs(args []string) (id, verdict, reason string, allowSecret bool, err error) {
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--reason" || arg == "-reason":
			if i+1 >= len(args) {
				return "", "", "", false, fmt.Errorf("memory rate: --reason requires a value")
			}
			i++
			reason = args[i]
		case strings.HasPrefix(arg, "--reason="):
			reason = strings.TrimPrefix(arg, "--reason=")
		case strings.HasPrefix(arg, "-reason="):
			reason = strings.TrimPrefix(arg, "-reason=")
		case arg == "--allow-secret" || arg == "-allow-secret":
			allowSecret = true
		case strings.HasPrefix(arg, "--allow-secret=") || strings.HasPrefix(arg, "-allow-secret="):
			raw := strings.TrimPrefix(strings.TrimPrefix(arg, "--allow-secret="), "-allow-secret=")
			v, perr := strconv.ParseBool(raw)
			if perr != nil {
				return "", "", "", false, fmt.Errorf("memory rate: invalid --allow-secret value %q", raw)
			}
			allowSecret = v
		case strings.HasPrefix(arg, "-"):
			return "", "", "", false, fmt.Errorf("memory rate: unknown flag %q", arg)
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 2 {
		return "", "", "", false, fmt.Errorf("usage: recarto memory rate <id> <verified|noisy|outdated|incorrect> [--reason \"...\"] [--allow-secret]")
	}
	return pos[0], pos[1], reason, allowSecret, nil
}

func parseValidatedRateArgs(w io.Writer, args []string) (id string, v memory.Verdict, reason string, allowSecret, helped bool, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--reason" || arg == "-reason" {
			i++
			continue
		}
		if arg == "-h" || arg == "--help" || (i == 0 && arg == "help") {
			_, err := fmt.Fprintln(w, "usage: recarto memory rate <id> <verified|noisy|outdated|incorrect> [--reason \"...\"] [--allow-secret]")
			return "", "", "", false, true, err
		}
	}
	id, verdictStr, reason, allowSecret, err := parseRateArgs(args)
	if err != nil {
		return "", "", "", false, false, err
	}
	v = memory.Verdict(verdictStr)
	if !v.Valid() {
		return "", "", "", false, false, fmt.Errorf("invalid verdict %q (must be verified, noisy, outdated or incorrect)", verdictStr)
	}
	if v.IsDispute() && strings.TrimSpace(reason) == "" {
		return "", "", "", false, false, fmt.Errorf("--reason is required for %s verdict", verdictStr)
	}
	return id, v, reason, allowSecret, false, nil
}

func memoryRate(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	id, v, reason, allowSecret, helped, err := parseValidatedRateArgs(w, args)
	if helped || err != nil {
		return err
	}

	sessionID, err := cliSessionID(a.Clock)
	if err != nil {
		return err
	}

	resolved, found, err := app.ResolveMemoryID(ctx, a.MemoryTargets(), id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("memory %q not found", id)
	}
	var worktree string
	if resolved.Target.Repo != nil {
		worktree = resolved.Target.Repo.Git.Worktree
	}
	res, err := resolved.Target.Engine.Rate(ctx, memory.RateInput{
		ID:          resolved.ID,
		SessionID:   sessionID,
		Verdict:     v,
		Reason:      reason,
		Worktree:    worktree,
		AllowSecret: allowSecret,
	})
	if err != nil {
		return err
	}
	if res.Action == memory.RateActionNotFound {
		return fmt.Errorf("memory %q not found", id)
	}
	if res.Action != memory.RateActionUnchanged {
		a.SignalSync()
	}

	switch res.Action {
	case memory.RateActionDisputed:
		_, err = fmt.Fprintf(w, "%s: disputed (%d/%d)\n", res.ID, res.ActiveDisputes, res.DisputeThreshold)
	default:
		_, err = fmt.Fprintf(w, "%s: %s\n", res.ID, res.Action)
	}
	return err
}

func memoryDisputed(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	includeDrifted, helped, err := parseMemoryDisputedFlags(w, args)
	if err != nil || helped {
		return err
	}

	threshold := memory.DisputeArchiveThreshold()
	type triageEntry struct {
		rec     *memory.Record
		drifted []memory.Ref
	}
	var entries []triageEntry
	byID := make(map[string]int)

	addDisputed := func(list []*memory.Record) {
		for _, r := range list {
			if _, ok := byID[r.ID]; !ok {
				byID[r.ID] = len(entries)
				entries = append(entries, triageEntry{rec: r})
			}
		}
	}

	for _, rc := range a.AllRepos() {
		list, err := rc.Engine.ListDisputed(ctx, "")
		if err != nil {
			return err
		}
		addDisputed(list)
	}
	if a.Workspace != nil {
		list, err := a.Workspace.Engine.ListDisputed(ctx, "")
		if err != nil {
			return err
		}
		addDisputed(list)
	}

	if includeDrifted {
		for _, rc := range a.AllRepos() {
			dlist, err := rc.Engine.ListDrifted(ctx, rc.Git.Worktree, "")
			if err != nil {
				return err
			}
			for _, d := range dlist {
				if idx, ok := byID[d.Record.ID]; ok {
					entries[idx].drifted = d.DriftedRefs
				} else {
					byID[d.Record.ID] = len(entries)
					entries = append(entries, triageEntry{rec: d.Record, drifted: d.DriftedRefs})
				}
			}
		}
	}

	if len(entries) == 0 {
		if includeDrifted {
			_, err := fmt.Fprintln(w, "No active disputed or drifted memories.")
			return err
		}
		_, err := fmt.Fprintln(w, "No active disputed memories.")
		return err
	}
	for _, e := range entries {
		r := e.rec
		pin := ""
		if r.Pinned {
			pin = " [pinned]"
		}
		if !includeDrifted {
			count := fmt.Sprintf("%d/%d", r.ActiveDisputeCount, threshold)
			if r.Pinned {
				count = fmt.Sprintf("%d sessions", r.ActiveDisputeCount)
			}
			if _, err := fmt.Fprintf(w, "%s [%s%s] (%s) %s — %s\n",
				r.ID, r.Kind, pin, count, r.Title, r.DisputeReason); err != nil {
				return err
			}
			continue
		}
		var details []string
		if r.ActiveDisputeCount > 0 {
			if r.Pinned {
				details = append(details, fmt.Sprintf("disputed %d sessions", r.ActiveDisputeCount))
			} else {
				details = append(details, fmt.Sprintf("disputed %d/%d", r.ActiveDisputeCount, threshold))
			}
		}
		if len(e.drifted) > 0 {
			refs := make([]string, 0, len(e.drifted))
			for _, d := range e.drifted {
				refs = append(refs, d.Value)
			}
			details = append(details, "drifted: "+strings.Join(refs, ", "))
		}
		details = append(details, fmt.Sprintf("votes +%d/-%d/~%d", r.UpvoteCount, r.DownvoteCount, r.NoiseCount))
		line := fmt.Sprintf("%s [%s%s] (%s) %s", r.ID, r.Kind, pin, strings.Join(details, "; "), r.Title)
		if r.ActiveDisputeCount > 0 && r.DisputeReason != "" {
			line += " — " + r.DisputeReason
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}
