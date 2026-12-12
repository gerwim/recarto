package syncserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/version"
)

const (
	maxTriageMCPBytes      = 1 << 20 // 1 MiB
	defaultTriageListLimit = 50
	maxTriageListLimit     = 200
)

// ListRecartoIssuesInput is the input schema for list_recarto_issues.
type ListRecartoIssuesInput struct {
	Status string `json:"status,omitempty" jsonschema:"filter by status: open (default), fixed, or all"`
	Limit  int    `json:"limit,omitempty" jsonschema:"max reports per page (default 50, max 200)"`
	Offset int    `json:"offset,omitempty" jsonschema:"skip the first N ranked reports to fetch the next page (default 0)"`
}

// IssueSummary is one compact row returned by list_recarto_issues.
type IssueSummary struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Type     string `json:"type"`
	Severity string `json:"severity,omitempty"`
	Count    int    `json:"count"`
}

// ListRecartoIssuesOutput is the output payload for list_recarto_issues.
type ListRecartoIssuesOutput struct {
	Issues     []IssueSummary `json:"issues"`
	Count      int            `json:"count"`
	Total      int            `json:"total"`
	HasMore    bool           `json:"has_more"`
	NextOffset int            `json:"next_offset,omitempty"`
}

// GetRecartoIssueInput is the input schema for get_recarto_issue.
type GetRecartoIssueInput struct {
	ID string `json:"id" jsonschema:"stable issue report ID"`
}

// IssueDetail is the full view returned by get_recarto_issue.
type IssueDetail struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Status         string   `json:"status"`
	Type           string   `json:"type"`
	Severity       string   `json:"severity,omitempty"`
	Count          int      `json:"count"`
	Detail         string   `json:"detail"`
	Tool           string   `json:"tool,omitempty"`
	Repro          string   `json:"repro,omitempty"`
	SuggestedFix   string   `json:"suggested_fix,omitempty"`
	RecartoVersion string   `json:"recarto_version,omitempty"`
	SourceRepos    []string `json:"source_repos"`
	FixRef         string   `json:"fix_ref,omitempty"`
	CreatedAt      int64    `json:"created_at"`
	UpdatedAt      int64    `json:"updated_at"`
}

// GetRecartoIssueOutput is the output payload for get_recarto_issue.
type GetRecartoIssueOutput struct {
	Found bool         `json:"found"`
	Issue *IssueDetail `json:"issue,omitempty"`
}

// ResolveRecartoIssueInput is the input schema for resolve_recarto_issue.
type ResolveRecartoIssueInput struct {
	ID     string `json:"id" jsonschema:"stable ID of the open issue report to mark fixed"`
	FixRef string `json:"fix_ref,omitempty" jsonschema:"optional fix reference such as a Git commit hash or PR link"`
}

// ResolveRecartoIssueOutput is the output payload for resolve_recarto_issue.
type ResolveRecartoIssueOutput struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Status  string `json:"status,omitempty"`
	FixRef  string `json:"fix_ref,omitempty"`
	Message string `json:"message"`
}

func (s *Server) triageRoute() http.HandlerFunc {
	if !s.triageEnabled() {
		return func(w http.ResponseWriter, _ *http.Request) {
			httpError(w, http.StatusServiceUnavailable, "remote issue triage is unavailable: no distinct maintainer key configured")
		}
	}
	mcpSrv := s.newTriageMCPServer()
	// Stateless + JSONResponse avoids session state across restarts and SSE
	// buffering behind reverse proxies. DisableLocalhostProtection is required
	// because recarto server commonly sits behind a host-based reverse proxy on
	// 127.0.0.1 forwarding the public Host header; requireTriageKey authenticates
	// every request before the MCP handler runs.
	streamHandler := sdk.NewStreamableHTTPHandler(
		func(*http.Request) *sdk.Server { return mcpSrv },
		&sdk.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			DisableLocalhostProtection: true,
		},
	)
	return s.requireTriageKey(withMaxBody(maxTriageMCPBytes, streamHandler.ServeHTTP))
}

func withMaxBody(limit int64, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next(w, r)
	}
}

func listIssuesInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[ListRecartoIssuesInput](nil)
	if err != nil {
		panic(err)
	}
	if p := schema.Properties["status"]; p != nil {
		p.Enum = []any{"open", "fixed", "all"}
	}
	return schema
}

func (s *Server) newTriageMCPServer() *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "recarto-triage", Version: version.Version}, nil)

	sdk.AddTool(srv, &sdk.Tool{
		Name:        "list_recarto_issues",
		Description: "List central Recarto issue reports across all projects and report types, ranked by occurrence count then most recent. Defaults to open reports; page with offset and limit to reach every match.",
		InputSchema: listIssuesInputSchema(),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in ListRecartoIssuesInput) (*sdk.CallToolResult, ListRecartoIssuesOutput, error) {
		out, err := s.listRecartoIssues(ctx, in)
		return nil, out, err
	})

	sdk.AddTool(srv, &sdk.Tool{
		Name:        "get_recarto_issue",
		Description: "Get full details of an open or fixed central Recarto issue report by ID.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in GetRecartoIssueInput) (*sdk.CallToolResult, GetRecartoIssueOutput, error) {
		out, err := s.getRecartoIssue(ctx, in)
		return nil, out, err
	})

	sdk.AddTool(srv, &sdk.Tool{
		Name:        "resolve_recarto_issue",
		Description: "Mark an open central Recarto issue report as fixed, optionally recording a fix reference such as a Git commit hash. Does not overwrite an existing fix.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in ResolveRecartoIssueInput) (*sdk.CallToolResult, ResolveRecartoIssueOutput, error) {
		out, err := s.resolveRecartoIssue(ctx, in)
		return nil, out, err
	})

	return srv
}

func (s *Server) listRecartoIssues(ctx context.Context, in ListRecartoIssuesInput) (ListRecartoIssuesOutput, error) {
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "open"
	}
	switch status {
	case "open", "fixed", "all":
	default:
		return ListRecartoIssuesOutput{}, fmt.Errorf("status must be open, fixed, or all")
	}
	if in.Limit < 0 {
		return ListRecartoIssuesOutput{}, errors.New("limit must be non-negative")
	}
	if in.Offset < 0 {
		return ListRecartoIssuesOutput{}, errors.New("offset must be non-negative")
	}
	limit := in.Limit
	if limit == 0 {
		limit = defaultTriageListLimit
	} else if limit > maxTriageListLimit {
		limit = maxTriageListLimit
	}

	inbox, err := s.issueInbox()
	if err != nil {
		return ListRecartoIssuesOutput{}, err
	}

	return listIssuePage(ctx, inbox.eng.List, status, limit, in.Offset)
}

// listIssuePage selects reports with a single list call so every response
// reflects one consistent set of unique reports.
func listIssuePage(ctx context.Context, list func(context.Context, memory.ListFilter) ([]*memory.Record, error), status string, limit, offset int) (ListRecartoIssuesOutput, error) {
	f := memory.ListFilter{Kind: memory.KindFeedback, Status: "active", IncludeResolved: status == "all"}
	if status == "fixed" {
		f.Status = "resolved"
	}
	recs, err := list(ctx, f)
	if err != nil {
		return ListRecartoIssuesOutput{}, err
	}

	feedback.SortReports(recs)
	total := len(recs)
	start := min(offset, total)
	end := min(start+limit, total)
	page := recs[start:end]

	issues := make([]IssueSummary, 0, len(page))
	for _, r := range page {
		issues = append(issues, IssueSummary{
			ID:       r.ID,
			Title:    r.Title,
			Status:   issueStatusString(r.Status),
			Type:     feedback.ExtraString(r, "signal_type"),
			Severity: feedback.ExtraString(r, "severity"),
			Count:    r.ReinforcementCount + 1,
		})
	}

	hasMore := end < total
	nextOffset := 0
	if hasMore {
		nextOffset = end
	}
	return ListRecartoIssuesOutput{
		Issues:     issues,
		Count:      len(issues),
		Total:      total,
		HasMore:    hasMore,
		NextOffset: nextOffset,
	}, nil
}

func (s *Server) getRecartoIssue(ctx context.Context, in GetRecartoIssueInput) (GetRecartoIssueOutput, error) {
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return GetRecartoIssueOutput{}, errors.New("id is required")
	}
	inbox, err := s.issueInbox()
	if err != nil {
		return GetRecartoIssueOutput{}, err
	}
	r, err := inbox.eng.GetByID(ctx, id)
	if err != nil {
		return GetRecartoIssueOutput{}, err
	}
	if r == nil || r.Kind != memory.KindFeedback || (r.Status != "active" && r.Status != "resolved") {
		return GetRecartoIssueOutput{Found: false}, nil
	}
	return GetRecartoIssueOutput{
		Found: true,
		Issue: &IssueDetail{
			ID:             r.ID,
			Title:          r.Title,
			Status:         issueStatusString(r.Status),
			Type:           feedback.ExtraString(r, "signal_type"),
			Severity:       feedback.ExtraString(r, "severity"),
			Count:          r.ReinforcementCount + 1,
			Detail:         feedback.ReportDetail(r),
			Tool:           feedback.ExtraString(r, "tool"),
			Repro:          feedback.ExtraString(r, "repro"),
			SuggestedFix:   feedback.ExtraString(r, "suggested_fix"),
			RecartoVersion: feedback.ExtraString(r, "recarto_version"),
			SourceRepos:    feedback.SourceRepos(r),
			FixRef:         feedback.ExtraString(r, "resolution_note"),
			CreatedAt:      r.CreatedAt,
			UpdatedAt:      r.UpdatedAt,
		},
	}, nil
}

func (s *Server) resolveRecartoIssue(ctx context.Context, in ResolveRecartoIssueInput) (ResolveRecartoIssueOutput, error) {
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return ResolveRecartoIssueOutput{}, errors.New("id is required")
	}
	fixRef := strings.TrimSpace(in.FixRef)

	inbox, err := s.issueInbox()
	if err != nil {
		return ResolveRecartoIssueOutput{}, err
	}
	res, err := inbox.eng.ResolveFeedbackWithResult(ctx, id, fixRef)
	if err != nil {
		return ResolveRecartoIssueOutput{}, err
	}
	switch res.Status {
	case memory.FeedbackResolved:
		msg := "Marked issue report as fixed."
		if res.FixRef != "" {
			msg = fmt.Sprintf("Marked issue report as fixed (fix_ref: %s).", res.FixRef)
		}
		return ResolveRecartoIssueOutput{
			ID:      id,
			Outcome: "resolved",
			Status:  "fixed",
			FixRef:  res.FixRef,
			Message: msg,
		}, nil
	case memory.FeedbackAlreadyFixed:
		msg := "Issue report was already fixed; existing state kept unchanged."
		if res.FixRef != "" {
			msg = fmt.Sprintf("Issue report was already fixed; preserved existing fix_ref %s.", res.FixRef)
		}
		return ResolveRecartoIssueOutput{
			ID:      id,
			Outcome: "already_fixed",
			Status:  "fixed",
			FixRef:  res.FixRef,
			Message: msg,
		}, nil
	default:
		return ResolveRecartoIssueOutput{
			ID:      id,
			Outcome: "not_found",
			Message: "No issue report found with that ID.",
		}, nil
	}
}

func issueStatusString(status string) string {
	if status == "resolved" {
		return "fixed"
	}
	return "open"
}
