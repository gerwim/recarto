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

func memoryShow(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("memory show", flag.ContinueOnError)
	fs.SetOutput(w)
	branch := fs.String("branch", "", "limit to a branch (default: all branches)")
	if helped, err := parseFlags(fs, args); err != nil || helped {
		return err
	}

	recs, err := a.Engine.List(ctx, memory.ListFilter{Branch: *branch})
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

func memoryRate(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	id, verdictStr, reason, allowSecret, err := parseRateArgs(args)
	if err != nil {
		return err
	}
	v := memory.Verdict(verdictStr)
	if !v.Valid() {
		return fmt.Errorf("invalid verdict %q (must be verified, noisy, outdated or incorrect)", verdictStr)
	}
	if v.IsDispute() && strings.TrimSpace(reason) == "" {
		return fmt.Errorf("--reason is required for %s verdict", verdictStr)
	}

	sessionID, err := cliSessionID(a.Clock)
	if err != nil {
		return err
	}

	var engines []*memory.Engine
	for _, rc := range a.AllRepos() {
		engines = append(engines, rc.Engine)
	}
	if a.Workspace != nil {
		engines = append(engines, a.Workspace.Engine)
	}

	var res memory.RateResult
	found := false
	for _, eng := range engines {
		r, err := eng.Rate(ctx, memory.RateInput{
			ID:          id,
			SessionID:   sessionID,
			Verdict:     v,
			Reason:      reason,
			AllowSecret: allowSecret,
		})
		if err != nil {
			return err
		}
		if r.Action != memory.RateActionNotFound {
			res = r
			found = true
			break
		}
	}
	if !found {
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
	fs := flag.NewFlagSet("memory disputed", flag.ContinueOnError)
	fs.SetOutput(w)
	if helped, err := parseFlags(fs, args); err != nil || helped {
		return err
	}

	threshold := memory.DisputeArchiveThreshold()
	var recs []*memory.Record
	seen := make(map[string]bool)
	for _, rc := range a.AllRepos() {
		list, err := rc.Engine.ListDisputed(ctx, "")
		if err != nil {
			return err
		}
		for _, r := range list {
			if !seen[r.ID] {
				seen[r.ID] = true
				recs = append(recs, r)
			}
		}
	}
	if a.Workspace != nil {
		list, err := a.Workspace.Engine.ListDisputed(ctx, "")
		if err != nil {
			return err
		}
		for _, r := range list {
			if !seen[r.ID] {
				seen[r.ID] = true
				recs = append(recs, r)
			}
		}
	}

	if len(recs) == 0 {
		_, err := fmt.Fprintln(w, "No active disputed memories.")
		return err
	}
	for _, r := range recs {
		pin := ""
		count := fmt.Sprintf("%d/%d", r.ActiveDisputeCount, threshold)
		if r.Pinned {
			pin = " [pinned]"
			count = fmt.Sprintf("%d sessions", r.ActiveDisputeCount)
		}
		if _, err := fmt.Fprintf(w, "%s [%s%s] (%s) %s — %s\n",
			r.ID, r.Kind, pin, count, r.Title, r.DisputeReason); err != nil {
			return err
		}
	}
	return nil
}
