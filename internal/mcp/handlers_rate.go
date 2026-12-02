package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/memory"
)

// RateReplacementInput describes an inline replacement memory for rate_memory.
type RateReplacementInput struct {
	Body    string   `json:"body" jsonschema:"replacement memory content"`
	Title   string   `json:"title,omitempty" jsonschema:"short one-line summary"`
	Kind    string   `json:"kind,omitempty" jsonschema:"memory kind (default: inherit replaced memory's kind)"`
	Files   []string `json:"files,omitempty" jsonschema:"related file paths"`
	Symbols []string `json:"symbols,omitempty" jsonschema:"related symbol names"`
	Tags    []string `json:"tags,omitempty" jsonschema:"freeform tags"`
	Global  bool     `json:"global,omitempty" jsonschema:"store repo-global instead of branch-scoped"`
	Pinned  bool     `json:"pinned,omitempty" jsonschema:"pin so it is never evicted"`
}

// RateMemoryItemInput is one rating entry in rate_memory.
type RateMemoryItemInput struct {
	ID          string                `json:"id" jsonschema:"id of the memory to rate"`
	Verdict     string                `json:"verdict" jsonschema:"verified, noisy, outdated or incorrect"`
	Reason      string                `json:"reason,omitempty" jsonschema:"required for outdated and incorrect; optional for verified and noisy"`
	Replacement *RateReplacementInput `json:"replacement,omitempty" jsonschema:"replacement memory (only with outdated or incorrect); omitting files, symbols and tags inherits refs"`
}

// RateMemoryInput is the argument to the rate_memory tool.
type RateMemoryInput struct {
	Items []RateMemoryItemInput `json:"items" jsonschema:"1 to 20 memory ratings"`
	Repo  string                `json:"repo,omitempty" jsonschema:"restrict lookup to this served repo (name or path)"`
}

// RateMemoryItemOutput is the per-item outcome of rate_memory.
type RateMemoryItemOutput struct {
	ID               string `json:"id"`
	Action           string `json:"action"`
	ReplacementID    string `json:"replacement_id,omitempty"`
	ActiveDisputes   int    `json:"active_disputes,omitempty"`
	DisputeThreshold int    `json:"dispute_threshold,omitempty"`
}

// RateMemoryOutput is the result of rate_memory.
type RateMemoryOutput struct {
	Results []RateMemoryItemOutput `json:"results"`
}

func rateMemorySchema(sv app.Served) *jsonschema.Schema {
	s := inputSchema[RateMemoryInput](sv)
	if items := s.Properties["items"]; items != nil {
		min, max := 1, 20
		items.MinItems = &min
		items.MaxItems = &max
		if itemSchema := items.Items; itemSchema != nil {
			withEnum(itemSchema, "verdict",
				string(memory.VerdictVerified),
				string(memory.VerdictNoisy),
				string(memory.VerdictOutdated),
				string(memory.VerdictIncorrect),
			)
			if rep := itemSchema.Properties["replacement"]; rep != nil {
				withEnum(rep, "kind", kindStrings(sv.Features)...)
			}
		}
	}
	return s
}

type rateStoreTarget struct {
	eng      *memory.Engine
	branch   string
	worktree string
}

func validateRateBatch(a *app.App, items []RateMemoryItemInput) error {
	for i, item := range items {
		if strings.TrimSpace(item.ID) == "" {
			return fmt.Errorf("items[%d]: id is required", i)
		}
		v := memory.Verdict(item.Verdict)
		if !v.Valid() {
			return fmt.Errorf("items[%d]: invalid verdict %q (must be verified, noisy, outdated or incorrect)", i, item.Verdict)
		}
		if v.IsDispute() && strings.TrimSpace(item.Reason) == "" {
			return fmt.Errorf("items[%d]: reason is required for %s verdict", i, item.Verdict)
		}
		if item.Replacement != nil {
			if !v.IsDispute() {
				return fmt.Errorf("items[%d]: replacement is only valid with outdated or incorrect verdicts", i)
			}
			if strings.TrimSpace(item.Replacement.Body) == "" {
				return fmt.Errorf("items[%d]: replacement body is required", i)
			}
			if item.Replacement.Kind != "" {
				k := memory.Kind(item.Replacement.Kind)
				if !k.Valid() || k == memory.KindFeedback || (k == memory.KindTodo && !a.Features.On(features.Todos)) {
					return fmt.Errorf("items[%d]: invalid replacement kind %q", i, item.Replacement.Kind)
				}
			}
		}
		var rep *memory.RateReplacement
		if item.Replacement != nil {
			rep = &memory.RateReplacement{
				Title: item.Replacement.Title,
				Body:  item.Replacement.Body,
				Refs:  refsFrom("", nil, nil, item.Replacement.Tags),
			}
		}
		if err := memory.CheckRateSecrets(memory.RateInput{
			Reason:      item.Reason,
			Replacement: rep,
		}); err != nil {
			return fmt.Errorf("items[%d]: %w", i, err)
		}
	}
	return nil
}

func resolveRateTargets(a *app.App, repo string) ([]rateStoreTarget, error) {
	if repo != "" {
		t, err := repoTarget(a, repo)
		if err != nil {
			return nil, err
		}
		return []rateStoreTarget{{eng: t.Engine, branch: t.Git.Branch, worktree: t.Git.Worktree}}, nil
	}
	var targets []rateStoreTarget
	for _, rc := range a.AllRepos() {
		targets = append(targets, rateStoreTarget{eng: rc.Engine, branch: rc.Git.Branch, worktree: rc.Git.Worktree})
	}
	if a.Workspace != nil {
		targets = append(targets, rateStoreTarget{eng: a.Workspace.Engine})
	}
	return targets, nil
}

func buildRateReplacement(st rateStoreTarget, r *RateReplacementInput) *memory.RateReplacement {
	if r == nil {
		return nil
	}
	inheritRefs := r.Files == nil && r.Symbols == nil && r.Tags == nil
	var refs []memory.Ref
	if !inheritRefs {
		refs = refsFrom(st.worktree, r.Files, r.Symbols, r.Tags)
	}
	return &memory.RateReplacement{
		Body:        r.Body,
		Title:       r.Title,
		Kind:        memory.Kind(r.Kind),
		Refs:        refs,
		InheritRefs: inheritRefs,
		Branch:      st.branch,
		Global:      r.Global,
		Worktree:    st.worktree,
		Author:      "mcp",
		Source:      "mcp",
		Pinned:      r.Pinned,
	}
}

func rateOneItem(ctx context.Context, targets []rateStoreTarget, sessionID string, item RateMemoryItemInput) (RateMemoryItemOutput, bool, error) {
	for _, st := range targets {
		r, err := st.eng.Rate(ctx, memory.RateInput{
			ID:          item.ID,
			SessionID:   sessionID,
			Verdict:     memory.Verdict(item.Verdict),
			Reason:      item.Reason,
			Worktree:    st.worktree,
			Replacement: buildRateReplacement(st, item.Replacement),
		})
		if err != nil {
			return RateMemoryItemOutput{}, false, err
		}
		if r.Action == memory.RateActionNotFound {
			continue
		}
		out := RateMemoryItemOutput{
			ID:            r.ID,
			Action:        string(r.Action),
			ReplacementID: r.ReplacementID,
		}
		if r.Action == memory.RateActionDisputed {
			out.ActiveDisputes = r.ActiveDisputes
			out.DisputeThreshold = r.DisputeThreshold
		}
		return out, r.Action != memory.RateActionUnchanged, nil
	}
	return RateMemoryItemOutput{ID: item.ID, Action: string(memory.RateActionNotFound)}, false, nil
}

func rateMemory(ctx context.Context, a *app.App, sessionID string, in RateMemoryInput) (RateMemoryOutput, error) {
	if len(in.Items) < 1 || len(in.Items) > 20 {
		return RateMemoryOutput{}, fmt.Errorf("items must contain 1 to 20 entries (got %d)", len(in.Items))
	}
	targets, err := resolveRateTargets(a, in.Repo)
	if err != nil {
		return RateMemoryOutput{}, err
	}
	if err := validateRateBatch(a, in.Items); err != nil {
		return RateMemoryOutput{}, err
	}

	results := make([]RateMemoryItemOutput, 0, len(in.Items))
	mutated := false
	defer func() {
		if mutated {
			a.SignalSync()
		}
	}()
	for _, item := range in.Items {
		out, itemMutated, err := rateOneItem(ctx, targets, sessionID, item)
		if err != nil {
			return RateMemoryOutput{}, err
		}
		if itemMutated {
			mutated = true
		}
		results = append(results, out)
	}
	return RateMemoryOutput{Results: results}, nil
}
