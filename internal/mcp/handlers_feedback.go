package mcp

import (
	"context"
	"fmt"
	"sort"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/gitctx"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/remotesync"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
	"github.com/gerwim/recarto/internal/version"
)

// ReportRecartoIssueInput are the arguments to report_recarto_issue. signal_type,
// title and detail are required; the rest are optional. Context (source repo,
// version) is auto-captured by the handler — the agent does not supply it.
type ReportRecartoIssueInput struct {
	SignalType   string `json:"signal_type" jsonschema:"error (a tool failed or returned a clearly wrong empty result), quality (wrong ranking or result), friction (confusing to use) or gap (a missing capability)"`
	Title        string `json:"title" jsonschema:"one-line summary of the problem"`
	Detail       string `json:"detail" jsonschema:"what you did, expected and got"`
	Tool         string `json:"tool,omitempty" jsonschema:"the Recarto tool involved, e.g. search_content"`
	Severity     string `json:"severity,omitempty" jsonschema:"low, medium, or high"`
	Repro        string `json:"repro,omitempty" jsonschema:"the call and arguments that triggered it"`
	SuggestedFix string `json:"suggested_fix,omitempty" jsonschema:"your proposed fix, if any"`
}

// ReportRecartoIssueOutput is the result of report_recarto_issue.
type ReportRecartoIssueOutput struct {
	ID         string `json:"id" jsonschema:"id of the recorded or reinforced report"`
	Reinforced bool   `json:"reinforced" jsonschema:"true if a near-duplicate report (e.g. from another repo) was reinforced instead of duplicated"`
	Delivery   string `json:"delivery,omitempty" jsonschema:"remote delivery state: local, delivered, or unconfirmed"`
	Warning    string `json:"warning,omitempty" jsonschema:"present when delivery is unconfirmed; report was saved locally only"`
}

// reportRecartoIssue records a report about Recarto itself into the dedicated
// global feedback store (NOT the current repo's store). When sync is enabled
// and configured, it also delivers this occurrence one-way to the sync server
// within a bounded wait.
func reportRecartoIssue(ctx context.Context, a *app.App, in ReportRecartoIssueInput) (ReportRecartoIssueOutput, error) {
	if !a.Features.On(features.IssueReports) {
		return ReportRecartoIssueOutput{}, fmt.Errorf("issue-reports is disabled")
	}
	if in.SignalType == "" || in.Title == "" || in.Detail == "" {
		return ReportRecartoIssueOutput{}, fmt.Errorf("signal_type, title and detail are required")
	}
	if !feedback.ValidSignalType(in.SignalType) {
		return ReportRecartoIssueOutput{}, fmt.Errorf("signal_type must be error, quality, friction, or gap")
	}
	// This handler is the only thing that opens the feedback store inside a
	// long-lived `serve` process, so it carries the proactive corruption check
	// (rate-limited to once a day by the store's stamp file).
	b, err := feedback.Open(a.Clock, store.WithQuickCheck(ctx))
	if err != nil {
		return ReportRecartoIssueOutput{}, err
	}
	// The report is committed before Close, so a close failure loses nothing.
	defer func() { _ = b.Close() }()

	repoID, repoName, repos := captureIssueSource(a)
	extra := map[string]any{
		"signal_type":      in.SignalType,
		"severity":         in.Severity,
		"tool":             in.Tool,
		"repro":            in.Repro,
		"suggested_fix":    in.SuggestedFix,
		"source_repo_id":   repoID,
		"source_repo_name": repoName,
		"recarto_version":  version.Version,
	}
	// Source repo(s) as tag refs: reinforce unions refs, so one entry accumulates
	// every repo it was reported from (occurrence count = reinforcement_count + 1).
	var refs []memory.Ref
	for _, r := range repos {
		refs = append(refs, memory.Ref{Type: memory.RefTag, Value: feedback.RepoRefPrefix + r})
	}
	id, reinforced, _, err := b.Engine.Record(ctx, memory.NewMemory{
		Kind:   memory.KindFeedback,
		Title:  in.Title,
		Body:   in.Title + "\n\n" + in.Detail, // body drives dedup + lexical match
		Refs:   refs,
		Branch: "", // global — feedback is not branch-scoped
		Author: "mcp",
		Source: "mcp",
		Extra:  extra,
	})
	if err != nil {
		return ReportRecartoIssueOutput{}, err
	}

	syncer := resolveIssueSyncer(a)
	if syncer == nil {
		return ReportRecartoIssueOutput{ID: id, Reinforced: reinforced, Delivery: "local"}, nil
	}

	occ := syncwire.IssueOccurrence{
		OccurrenceID:   ids.New(),
		SignalType:     in.SignalType,
		Title:          in.Title,
		Detail:         in.Detail,
		Tool:           in.Tool,
		Severity:       in.Severity,
		Repro:          in.Repro,
		SuggestedFix:   in.SuggestedFix,
		SourceRepoID:   repoID,
		SourceRepoName: repoName,
		SourceRepos:    repos,
		RecartoVersion: version.Version,
		ReportedAt:     a.Clock.Now().UnixMilli(),
	}
	delivered, derr := syncer.Deliver(ctx, b, occ)
	if delivered {
		return ReportRecartoIssueOutput{ID: id, Reinforced: reinforced, Delivery: "delivered"}, nil
	}
	if remotesync.IsPermanentRejection(derr) {
		return ReportRecartoIssueOutput{
			ID:         id,
			Reinforced: reinforced,
			Delivery:   "unconfirmed",
			Warning:    fmt.Sprintf("Saved locally, but the sync server rejected delivery (%v); it will not be retried.", derr),
		}, nil
	}
	return ReportRecartoIssueOutput{
		ID:         id,
		Reinforced: reinforced,
		Delivery:   "unconfirmed",
		Warning:    fmt.Sprintf("Saved locally, but delivery to the sync server is unconfirmed (%v). Pending delivery will retry on later syncs while local data survives.", derr),
	}, nil
}

func captureIssueSource(a *app.App) (repoID, repoName string, repos []string) {
	nameOrID := func(gc gitctx.Context) string {
		if gc.RepoName != "" {
			return gc.RepoName
		}
		return gc.RepoID
	}
	if !a.Git.NonGit {
		repoID, repoName = a.Git.RepoID, a.Git.RepoName
		seen := map[string]bool{}
		add := func(gc gitctx.Context) {
			if s := nameOrID(gc); s != "" && !seen[s] {
				seen[s] = true
				repos = append(repos, s)
			}
		}
		add(a.Git)
		for _, rc := range a.Repos {
			add(rc.Git)
		}
		return repoID, repoName, repos
	}
	if len(a.Repos) == 1 {
		gc := a.Repos[0].Git
		if s := nameOrID(gc); s != "" {
			repos = []string{s}
		}
		return gc.RepoID, gc.RepoName, repos
	}
	if len(a.Repos) > 1 {
		seen := map[string]bool{}
		for _, rc := range a.Repos {
			if s := nameOrID(rc.Git); s != "" && !seen[s] {
				seen[s] = true
				repos = append(repos, s)
			}
		}
		sort.Strings(repos)
		return "", "", repos
	}
	return "", "", nil
}

func resolveIssueSyncer(a *app.App) *remotesync.IssueSyncer {
	if !a.Features.On(features.Sync) || !a.Features.On(features.IssueReports) {
		return nil
	}
	live := features.Load()
	if !live.On(features.Sync) || !live.On(features.IssueReports) {
		return nil
	}
	if a.IssueSync != nil {
		return a.IssueSync
	}
	cfg := remotesync.ConfigFromEnv()
	if !cfg.Enabled() {
		return nil
	}
	s, _ := remotesync.NewIssueSyncer(cfg)
	return s
}
