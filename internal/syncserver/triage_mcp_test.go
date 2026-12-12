package syncserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/syncwire"
)

type headerRoundTripper struct {
	base    http.RoundTripper
	bearer  string
	hostHdr string
}

func (h *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if h.bearer != "" {
		clone.Header.Set("Authorization", "Bearer "+h.bearer)
	}
	if h.hostHdr != "" {
		clone.Host = h.hostHdr
	}
	return h.base.RoundTrip(clone)
}

func connectTriageMCP(t *testing.T, baseClient *http.Client, baseURL, bearer, hostHdr string) *sdk.ClientSession {
	t.Helper()
	httpClient := &http.Client{
		Transport: &headerRoundTripper{
			base:    baseClient.Transport,
			bearer:  bearer,
			hostHdr: hostHdr,
		},
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "kanship-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint:   baseURL + "/mcp",
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		t.Fatalf("connect MCP: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callTriageTool(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) transport error: %v", name, err)
	}
	return res
}

func decodeToolResult[T any](t *testing.T, res *sdk.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal structured content: %v (%s)", err, string(raw))
	}
	return out
}

func submitIssue(t *testing.T, client *http.Client, base, syncKey string, occ syncwire.IssueOccurrence) {
	t.Helper()
	resp := postGzipJSON(t, client, base+"/v1/issues", syncKey, occ)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/issues (%s) status = %d, want 200", occ.OccurrenceID, resp.StatusCode)
	}
}

func TestTriageMCPDisabledModeAndSyncUnaffected(t *testing.T) {
	for _, tc := range []struct {
		name      string
		triageKey string
	}{
		{name: "unset", triageKey: ""},
		{name: "blank", triageKey: "   "},
		{name: "matches sync key", triageKey: "sync-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := filepath.Join(t.TempDir(), "data")
			srv := New("sync-key", dataDir, WithTriageKey(tc.triageKey))
			t.Cleanup(func() { _ = srv.Close() })
			if srv.TriageEnabled() {
				t.Fatalf("TriageEnabled() = true for %s, want false", tc.name)
			}
			client, base := unixHTTPClient(t, srv.Handler())

			for _, bearer := range []string{"", "wrong-key", "sync-key", tc.triageKey} {
				resp := doReq(t, client, http.MethodPost, base+"/mcp", bearer, []byte(`{}`))
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusServiceUnavailable {
					t.Fatalf("POST /mcp (bearer=%q) status = %d, want 503", bearer, resp.StatusCode)
				}
			}

			// Disabled /mcp must not create the central inbox store.
			inboxPath := filepath.Join(dataDir, issueInboxDir, "store.db")
			if _, err := os.Stat(inboxPath); !os.IsNotExist(err) {
				t.Fatalf("inbox store created while triage disabled: stat err = %v", err)
			}

			// Ordinary sync and one-way issue submission keep working.
			pullResp := doReq(t, client, http.MethodGet, base+"/v1/repos/repo1/changes?since=0", "sync-key", nil)
			_ = pullResp.Body.Close()
			if pullResp.StatusCode != http.StatusOK {
				t.Fatalf("GET /v1/repos/repo1/changes status = %d, want 200", pullResp.StatusCode)
			}
			submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
				OccurrenceID: "occ-disabled-1",
				SignalType:   "error",
				Title:        "still accepted when triage disabled",
				Detail:       "One-way issue submission continues while triage is off.",
			})
		})
	}
}

func TestTriageMCPAuthIsolationRateLimitAndProxyHost(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	srv := New("sync-key", dataDir, WithTriageKey("maintainer-key"))
	t.Cleanup(func() { _ = srv.Close() })
	client, base := unixHTTPClient(t, srv.Handler())

	// Missing, non-Bearer, wrong token, and ordinary sync key all get 401 on /mcp.
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		for _, authHdr := range []string{"", "Basic dXNlcjpwYXNz", "Bearer wrong-key", "Bearer sync-key"} {
			req, err := http.NewRequest(method, base+"/mcp", strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			if authHdr != "" {
				req.Header.Set("Authorization", authHdr)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s /mcp (%q) status = %d, want 401", method, authHdr, resp.StatusCode)
			}
		}
	}

	// Auth rejections must not open the inbox.
	inboxPath := filepath.Join(dataDir, issueInboxDir, "store.db")
	if _, err := os.Stat(inboxPath); !os.IsNotExist(err) {
		t.Fatalf("inbox store opened before auth succeeded: %v", err)
	}

	// Maintainer key must not grant access to ordinary sync or issue-submission routes.
	for _, ep := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/v1/issues"},
		{http.MethodGet, "/v1/repos/repo1/changes?since=0"},
		{http.MethodPost, "/v1/repos/repo1/changes"},
		{http.MethodPost, "/v1/import"},
	} {
		resp := doReq(t, client, ep.method, base+ep.path, "maintainer-key", []byte(`{}`))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s with triage key: status = %d, want 401", ep.method, ep.path, resp.StatusCode)
		}
	}

	// Non-loopback Host header (reverse-proxy deployment) succeeds and exposes all 3 tools.
	session := connectTriageMCP(t, client, base, "maintainer-key", "recarto-sync.example.com")
	toolsResp, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range toolsResp.Tools {
		names = append(names, tool.Name)
	}
	wantNames := []string{"get_recarto_issue", "list_recarto_issues", "resolve_recarto_issue"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("tools = %v, want %v", names, wantNames)
	}

	// Rate limit runs before auth on /mcp.
	rlSrv := New("sync-key", filepath.Join(t.TempDir(), "rl"), WithTriageKey("maintainer-key"))
	rlSrv.limiter = newRateLimiter(0.001, 2)
	t.Cleanup(func() { _ = rlSrv.Close() })
	rlClient, rlBase := unixHTTPClient(t, rlSrv.Handler())

	for i := 0; i < 2; i++ {
		resp := doReq(t, rlClient, http.MethodPost, rlBase+"/mcp", "wrong-key", []byte(`{}`))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("request %d: status = %d, want 401", i, resp.StatusCode)
		}
	}
	resp := doReq(t, rlClient, http.MethodPost, rlBase+"/mcp", "wrong-key", []byte(`{}`))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("burst-exceeded /mcp status = %d, want 429", resp.StatusCode)
	}
}

func TestTriageMCPListRankingFilterPaginationAndErrors(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
	srv := New("sync-key", dataDir, WithTriageKey("maintainer-key"))
	srv.clk = clk
	t.Cleanup(func() { _ = srv.Close() })
	client, base := unixHTTPClient(t, srv.Handler())
	session := connectTriageMCP(t, client, base, "maintainer-key", "")

	// Empty inbox returns empty list (IsError: false), not an error.
	emptyOut := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{}))
	if len(emptyOut.Issues) != 0 || emptyOut.Count != 0 || emptyOut.Total != 0 || emptyOut.HasMore {
		t.Fatalf("empty list = %+v, want empty non-error", emptyOut)
	}

	gapID := seedAndVerifyListRanking(t, client, base, clk, session)
	verifyListPagination(t, client, base, clk, session, gapID)
	verifyListErrors(t, session)
}

func seedAndVerifyListRanking(t *testing.T, client *http.Client, base string, clk *clock.Fake, session *sdk.ClientSession) string {
	t.Helper()
	submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-old-1", SignalType: "error", Severity: "high",
		Title:       "parser crashes on malformed UTF-16 input",
		Detail:      "Opening a file with lone UTF-16 surrogates panics in parser.",
		SourceRepos: []string{"proj-a"},
	})
	clk.Advance(time.Minute)
	submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-old-2", SignalType: "error",
		Title:       "parser crashes on malformed UTF-16 input",
		Detail:      "Opening a file with lone UTF-16 surrogates panics in parser.",
		SourceRepos: []string{"proj-b"},
	})
	clk.Advance(time.Minute)
	submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-old-3", SignalType: "error",
		Title:       "parser crashes on malformed UTF-16 input",
		Detail:      "Opening a file with lone UTF-16 surrogates panics in parser.",
		SourceRepos: []string{"proj-c"},
	})
	clk.Advance(time.Minute)
	submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-qual-1", SignalType: "quality",
		Title:       "recall ranks archived docs above source files",
		Detail:      "Querying authentication middleware returns stale migration docs first.",
		SourceRepos: []string{"proj-a"},
	})
	clk.Advance(time.Minute)
	submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-fric-1", SignalType: "friction", Severity: "low",
		Title:       "flag ordering breaks subcommand parsing",
		Detail:      "Putting --verbose before subcommand fails without a hint.",
		SourceRepos: []string{"proj-b"},
	})
	clk.Advance(time.Minute)
	submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-gap-1", SignalType: "gap",
		Title:       "missing swift language grammar support",
		Detail:      "Indexing an iOS repository skips every .swift file silently.",
		SourceRepos: []string{"proj-c"},
	})

	allBefore := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{}))
	var gapID string
	for _, it := range allBefore.Issues {
		if it.Type == "gap" {
			gapID = it.ID
		}
	}
	if gapID == "" {
		t.Fatal("gap report not found in initial list")
	}
	clk.Advance(time.Minute)
	resolveRes := decodeToolResult[ResolveRecartoIssueOutput](t, callTriageTool(t, session, "resolve_recarto_issue", map[string]any{
		"id":      gapID,
		"fix_ref": "commit 1111111",
	}))
	if resolveRes.Outcome != "resolved" {
		t.Fatalf("resolve gap = %+v, want resolved", resolveRes)
	}

	// Default list: open only, ranked by occurrences desc (3, 1, 1) then most recent (friction > quality).
	openRes := callTriageTool(t, session, "list_recarto_issues", map[string]any{})
	openOut := decodeToolResult[ListRecartoIssuesOutput](t, openRes)
	if openOut.Total != 3 || openOut.Count != 3 || openOut.HasMore {
		t.Fatalf("openOut totals = %+v, want 3/3/false", openOut)
	}
	gotTypes := []string{openOut.Issues[0].Type, openOut.Issues[1].Type, openOut.Issues[2].Type}
	if !reflect.DeepEqual(gotTypes, []string{"error", "friction", "quality"}) {
		t.Fatalf("open order = %v, want [error friction quality]", gotTypes)
	}
	if openOut.Issues[0].Count != 3 || openOut.Issues[0].Severity != "high" || openOut.Issues[2].Severity != "" {
		t.Fatalf("unexpected open summaries: %+v", openOut.Issues)
	}

	// Verify compact summary omits unsupplied severity and does not leak detail/repro/source_repos.
	rawIssues := openRes.StructuredContent.(map[string]any)["issues"].([]any)
	qualSummary := rawIssues[2].(map[string]any)
	for _, forbidden := range []string{"severity", "detail", "repro", "source_repos"} {
		if _, exists := qualSummary[forbidden]; exists {
			t.Fatalf("compact summary leaked %q: %+v", forbidden, qualSummary)
		}
	}
	return gapID
}

func verifyListPagination(t *testing.T, client *http.Client, base string, clk *clock.Fake, session *sdk.ClientSession, gapID string) {
	t.Helper()
	fixedOut := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{"status": "fixed"}))
	if fixedOut.Total != 1 || fixedOut.Issues[0].ID != gapID || fixedOut.Issues[0].Status != "fixed" {
		t.Fatalf("fixedOut = %+v, want single fixed gap %s", fixedOut, gapID)
	}
	allOut := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{"status": "all"}))
	if allOut.Total != 4 {
		t.Fatalf("allOut.Total = %d, want 4", allOut.Total)
	}

	for i := 0; i < 4; i++ {
		clk.Advance(time.Minute)
		submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
			OccurrenceID: fmt.Sprintf("occ-page-%d", i),
			SignalType:   "friction",
			Title:        fmt.Sprintf("distinct pagination item %d with unique wording %c%c%c", i, 'A'+i, 'K'+i, 'Q'+i),
			Detail:       fmt.Sprintf("Unique problem description number %d affecting subsystem component %d in workspace.", i, i*17+3),
		})
	}
	seen := map[string]bool{}
	offset := 0
	for {
		page := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{
			"limit":  3,
			"offset": offset,
		}))
		if page.Total != 7 {
			t.Fatalf("page.Total = %d, want 7", page.Total)
		}
		for _, it := range page.Issues {
			if seen[it.ID] {
				t.Fatalf("duplicate ID %s across pages", it.ID)
			}
			seen[it.ID] = true
		}
		if !page.HasMore {
			if page.NextOffset != 0 {
				t.Fatalf("final page NextOffset = %d, want 0", page.NextOffset)
			}
			break
		}
		offset = page.NextOffset
	}
	if len(seen) != 7 {
		t.Fatalf("paginated count = %d, want 7", len(seen))
	}
	beyond := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{"offset": 100}))
	if len(beyond.Issues) != 0 || beyond.Count != 0 || beyond.Total != 7 || beyond.HasMore {
		t.Fatalf("beyond-end page = %+v, want empty page with total 7", beyond)
	}
}

func verifyListErrors(t *testing.T, session *sdk.ClientSession) {
	t.Helper()
	for _, badArgs := range []map[string]any{
		{"status": "bogus"},
		{"limit": -1},
		{"offset": -5},
	} {
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
			Name:      "list_recarto_issues",
			Arguments: badArgs,
		})
		if err == nil && !res.IsError {
			t.Fatalf("expected error for args %+v, got success %+v", badArgs, res.StructuredContent)
		}
	}

	brokenDir := filepath.Join(t.TempDir(), "broken")
	if err := os.MkdirAll(brokenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, issueInboxDir), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	brokenSrv := New("sync-key", brokenDir, WithTriageKey("maintainer-key"))
	t.Cleanup(func() { _ = brokenSrv.Close() })
	brokenClient, brokenBase := unixHTTPClient(t, brokenSrv.Handler())
	brokenSession := connectTriageMCP(t, brokenClient, brokenBase, "maintainer-key", "")
	brokenRes := callTriageTool(t, brokenSession, "list_recarto_issues", map[string]any{})
	if !brokenRes.IsError {
		t.Fatalf("expected IsError=true when inbox store fails to open, got %+v", brokenRes.StructuredContent)
	}
}

func TestTriageMCPGetResolveRestartAndStage1Recurrence(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
	srv1 := New("sync-key", dataDir, WithTriageKey("maintainer-key"))
	srv1.clk = clk
	client1, base1 := unixHTTPClient(t, srv1.Handler())
	session1 := connectTriageMCP(t, client1, base1, "maintainer-key", "")

	occ1 := syncwire.IssueOccurrence{
		OccurrenceID:   "occ-life-1",
		SignalType:     "error",
		Title:          "search_content rejects valid regex anchors",
		Detail:         "Calling search_content with ^func fails with invalid regex error.",
		Tool:           "search_content",
		Severity:       "high",
		Repro:          `search_content(pattern="^func", regex=true)`,
		SuggestedFix:   "compile RE2 pattern without extra escaping",
		RecartoVersion: "1.10.0",
		SourceRepos:    []string{"proj-b"},
	}
	submitIssue(t, client1, base1, "sync-key", occ1)
	clk.Advance(time.Minute)
	submitIssue(t, client1, base1, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-life-2",
		SignalType:   "error",
		Title:        "search_content rejects valid regex anchors",
		Detail:       "Calling search_content with ^func fails with invalid regex error.",
		SourceRepos:  []string{"proj-a"},
	})
	clk.Advance(time.Minute)
	submitIssue(t, client1, base1, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-scratch-1",
		SignalType:   "friction",
		Title:        "scratch directory warning is noisy",
		Detail:       "Running recarto status outside git prints a redundant path warning.",
	})

	listOut := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session1, "list_recarto_issues", map[string]any{}))
	if len(listOut.Issues) != 2 {
		t.Fatalf("listOut len = %d, want 2", len(listOut.Issues))
	}
	mainID, scratchID := listOut.Issues[0].ID, listOut.Issues[1].ID

	verifyGetBeforeResolve(t, session1, mainID, scratchID, occ1)

	clk.Advance(time.Minute)
	resFix := decodeToolResult[ResolveRecartoIssueOutput](t, callTriageTool(t, session1, "resolve_recarto_issue", map[string]any{
		"id":      mainID,
		"fix_ref": "commit deadbeef",
	}))
	if resFix.Outcome != "resolved" || resFix.Status != "fixed" || resFix.FixRef != "commit deadbeef" {
		t.Fatalf("resolve = %+v, want resolved with commit deadbeef", resFix)
	}

	if err := session1.Close(); err != nil {
		t.Fatal(err)
	}
	if err := srv1.Close(); err != nil {
		t.Fatal(err)
	}

	srv2 := New("sync-key", dataDir, WithTriageKey("maintainer-key"))
	srv2.clk = clk
	t.Cleanup(func() { _ = srv2.Close() })
	client2, base2 := unixHTTPClient(t, srv2.Handler())
	session2 := connectTriageMCP(t, client2, base2, "maintainer-key", "")

	verifyAfterRestartAndRecurrence(t, client2, base2, clk, session2, mainID, scratchID, occ1)
}

func verifyGetBeforeResolve(t *testing.T, session *sdk.ClientSession, mainID, scratchID string, occ1 syncwire.IssueOccurrence) {
	t.Helper()
	gotMain := decodeToolResult[GetRecartoIssueOutput](t, callTriageTool(t, session, "get_recarto_issue", map[string]any{"id": mainID}))
	if !gotMain.Found || gotMain.Issue == nil {
		t.Fatalf("get(%s) = %+v, want found", mainID, gotMain)
	}
	wantMain := IssueDetail{
		ID:             mainID,
		Title:          occ1.Title,
		Status:         "open",
		Type:           "error",
		Severity:       "high",
		Count:          2,
		Detail:         occ1.Detail,
		Tool:           "search_content",
		Repro:          occ1.Repro,
		SuggestedFix:   occ1.SuggestedFix,
		RecartoVersion: "1.10.0",
		SourceRepos:    []string{"proj-a", "proj-b"},
		CreatedAt:      gotMain.Issue.CreatedAt,
		UpdatedAt:      gotMain.Issue.UpdatedAt,
	}
	if !reflect.DeepEqual(*gotMain.Issue, wantMain) {
		t.Fatalf("get(%s) = %+v, want %+v", mainID, *gotMain.Issue, wantMain)
	}

	gotScratch := decodeToolResult[GetRecartoIssueOutput](t, callTriageTool(t, session, "get_recarto_issue", map[string]any{"id": scratchID}))
	if !gotScratch.Found || gotScratch.Issue.SourceRepos == nil || len(gotScratch.Issue.SourceRepos) != 0 {
		t.Fatalf("scratch source_repos = %#v, want empty non-nil slice", gotScratch.Issue)
	}

	gotMissing := decodeToolResult[GetRecartoIssueOutput](t, callTriageTool(t, session, "get_recarto_issue", map[string]any{"id": "missing-id"}))
	if gotMissing.Found || gotMissing.Issue != nil {
		t.Fatalf("get(missing) = %+v, want found=false", gotMissing)
	}
}

func verifyAfterRestartAndRecurrence(t *testing.T, client *http.Client, base string, clk *clock.Fake, session *sdk.ClientSession, mainID, scratchID string, occ1 syncwire.IssueOccurrence) {
	t.Helper()
	openAfter := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{}))
	if openAfter.Total != 1 || openAfter.Issues[0].ID != scratchID {
		t.Fatalf("openAfter restart = %+v, want only scratch report", openAfter)
	}
	gotFixed := decodeToolResult[GetRecartoIssueOutput](t, callTriageTool(t, session, "get_recarto_issue", map[string]any{"id": mainID}))
	if !gotFixed.Found || gotFixed.Issue.Status != "fixed" || gotFixed.Issue.FixRef != "commit deadbeef" {
		t.Fatalf("get after restart = %+v, want fixed with commit deadbeef", gotFixed.Issue)
	}

	for _, attempt := range []string{"commit cafebabe", ""} {
		rep := decodeToolResult[ResolveRecartoIssueOutput](t, callTriageTool(t, session, "resolve_recarto_issue", map[string]any{
			"id":      mainID,
			"fix_ref": attempt,
		}))
		if rep.Outcome != "already_fixed" || rep.Status != "fixed" || rep.FixRef != "commit deadbeef" {
			t.Fatalf("repeat resolve(%q) = %+v, want already_fixed preserving commit deadbeef", attempt, rep)
		}
	}
	nf := decodeToolResult[ResolveRecartoIssueOutput](t, callTriageTool(t, session, "resolve_recarto_issue", map[string]any{
		"id":      "unknown-id",
		"fix_ref": "commit 0000000",
	}))
	if nf.Outcome != "not_found" || nf.Status != "" {
		t.Fatalf("resolve unknown = %+v, want not_found", nf)
	}

	// Stage 1 retry of already-accepted occurrence_id is a no-op.
	submitIssue(t, client, base, "sync-key", occ1)
	if out := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{})); out.Total != 1 {
		t.Fatalf("retry of accepted occurrence_id opened a new report: %+v", out)
	}

	// Fresh recurrence opens a separate new report and leaves the fixed report untouched.
	clk.Advance(time.Minute)
	submitIssue(t, client, base, "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-life-3-recurrence",
		SignalType:   "error",
		Title:        "search_content rejects valid regex anchors",
		Detail:       "Calling search_content with ^func fails with invalid regex error.",
		SourceRepos:  []string{"proj-c"},
	})
	openAfterRecur := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{}))
	if openAfterRecur.Total != 2 {
		t.Fatalf("openAfterRecur.Total = %d, want 2", openAfterRecur.Total)
	}
	var newID string
	for _, it := range openAfterRecur.Issues {
		if it.ID != scratchID {
			newID = it.ID
		}
	}
	if newID == "" || newID == mainID {
		t.Fatalf("recurrence did not open a distinct new ID: newID=%q oldID=%q", newID, mainID)
	}
	oldCheck := decodeToolResult[GetRecartoIssueOutput](t, callTriageTool(t, session, "get_recarto_issue", map[string]any{"id": mainID}))
	if oldCheck.Issue.Status != "fixed" || oldCheck.Issue.Count != 2 || oldCheck.Issue.FixRef != "commit deadbeef" || !reflect.DeepEqual(oldCheck.Issue.SourceRepos, []string{"proj-a", "proj-b"}) {
		t.Fatalf("fixed report mutated by recurrence: %+v", oldCheck.Issue)
	}
}
