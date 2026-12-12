package syncserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/memory"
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

func closeTriageResource(t *testing.T, resource io.Closer) {
	t.Helper()
	if err := resource.Close(); err != nil {
		t.Errorf("close %T: %v", resource, err)
	}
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
	t.Cleanup(func() { closeTriageResource(t, session) })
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
	closeTriageResource(t, resp.Body)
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
			t.Cleanup(func() { closeTriageResource(t, srv) })
			if srv.TriageEnabled() {
				t.Fatalf("TriageEnabled() = true for %s, want false", tc.name)
			}
			client, base := unixHTTPClient(t, srv.Handler())

			for _, bearer := range []string{"", "wrong-key", "sync-key", tc.triageKey} {
				resp := doReq(t, client, http.MethodPost, base+"/mcp", bearer, []byte(`{}`))
				closeTriageResource(t, resp.Body)
				if resp.StatusCode != http.StatusServiceUnavailable {
					t.Fatalf("POST /mcp (bearer=%q) status = %d, want 503", bearer, resp.StatusCode)
				}
			}

			inboxPath := filepath.Join(dataDir, issueInboxDir, "store.db")
			if _, err := os.Stat(inboxPath); !os.IsNotExist(err) {
				t.Fatalf("inbox store created while triage disabled: stat err = %v", err)
			}

			pullResp := doReq(t, client, http.MethodGet, base+"/v1/repos/repo1/changes?since=0", "sync-key", nil)
			closeTriageResource(t, pullResp.Body)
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
	t.Cleanup(func() { closeTriageResource(t, srv) })
	client, base := unixHTTPClient(t, srv.Handler())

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
			closeTriageResource(t, resp.Body)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s /mcp (%q) status = %d, want 401", method, authHdr, resp.StatusCode)
			}
		}
	}

	inboxPath := filepath.Join(dataDir, issueInboxDir, "store.db")
	if _, err := os.Stat(inboxPath); !os.IsNotExist(err) {
		t.Fatalf("inbox store opened before auth succeeded: %v", err)
	}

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
		closeTriageResource(t, resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s with triage key: status = %d, want 401", ep.method, ep.path, resp.StatusCode)
		}
	}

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

	rlSrv := New("sync-key", filepath.Join(t.TempDir(), "rl"), WithTriageKey("maintainer-key"))
	rlSrv.limiter = newRateLimiter(0, 2)
	t.Cleanup(func() { closeTriageResource(t, rlSrv) })
	rlClient, rlBase := unixHTTPClient(t, rlSrv.Handler())

	for i := 0; i < 2; i++ {
		resp := doReq(t, rlClient, http.MethodPost, rlBase+"/mcp", "wrong-key", []byte(`{}`))
		closeTriageResource(t, resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("request %d: status = %d, want 401", i, resp.StatusCode)
		}
	}
	resp := doReq(t, rlClient, http.MethodPost, rlBase+"/mcp", "wrong-key", []byte(`{}`))
	closeTriageResource(t, resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("burst-exceeded /mcp status = %d, want 429", resp.StatusCode)
	}
}

func TestTriageMCPListRankingFilterPaginationAndErrors(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
	srv := New("sync-key", dataDir, WithTriageKey("maintainer-key"))
	srv.clk = clk
	t.Cleanup(func() { closeTriageResource(t, srv) })
	client, base := unixHTTPClient(t, srv.Handler())
	session := connectTriageMCP(t, client, base, "maintainer-key", "")

	emptyOut := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{}))
	if emptyOut.Issues == nil || len(emptyOut.Issues) != 0 || emptyOut.Count != 0 || emptyOut.Total != 0 || emptyOut.HasMore {
		t.Fatalf("empty list = %+v, want empty non-error", emptyOut)
	}

	ids := seedAndVerifyListRanking(t, client, base, clk, session)
	verifyListPagination(t, session, ids)
	verifyListErrors(t, session)
}

func seedAndVerifyListRanking(t *testing.T, client *http.Client, base string, clk *clock.Fake, session *sdk.ClientSession) map[string]string {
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

	initial := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{}))
	ids := map[string]string{}
	for _, it := range initial.Issues {
		ids[it.Type] = it.ID
	}
	seen := map[string]bool{}
	for _, typ := range []string{"error", "quality", "friction", "gap"} {
		id := ids[typ]
		if id == "" || seen[id] {
			t.Fatalf("report IDs by type = %v, want four distinct nonempty IDs", ids)
		}
		seen[id] = true
	}
	clk.Advance(time.Minute)
	resolveRes := decodeToolResult[ResolveRecartoIssueOutput](t, callTriageTool(t, session, "resolve_recarto_issue", map[string]any{
		"id":      ids["gap"],
		"fix_ref": "commit 1111111",
	}))
	if resolveRes.Outcome != "resolved" {
		t.Fatalf("resolve gap = %+v, want resolved", resolveRes)
	}

	// Ranked by occurrences desc (3, 1, 1), then most recent: the gap report was
	// updated last by its resolution.
	openRes := callTriageTool(t, session, "list_recarto_issues", map[string]any{})
	openOut := decodeToolResult[ListRecartoIssuesOutput](t, openRes)
	assertIssuePage(t, "default", openOut, []wantIssue{{ids["error"], "open"}, {ids["friction"], "open"}, {ids["quality"], "open"}}, 3, false, 0)
	if openOut.Issues[0].Count != 3 || openOut.Issues[0].Severity != "high" || openOut.Issues[2].Severity != "" {
		t.Fatalf("unexpected open summaries: %+v", openOut.Issues)
	}
	rawIssues := openRes.StructuredContent.(map[string]any)["issues"].([]any)
	qualSummary := rawIssues[2].(map[string]any)
	for _, forbidden := range []string{"severity", "detail", "repro", "source_repos"} {
		if _, exists := qualSummary[forbidden]; exists {
			t.Fatalf("compact summary leaked %q: %+v", forbidden, qualSummary)
		}
	}

	fixedOut := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{"status": "fixed"}))
	assertIssuePage(t, "fixed", fixedOut, []wantIssue{{ids["gap"], "fixed"}}, 1, false, 0)
	allOut := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{"status": "all"}))
	assertIssuePage(t, "all", allOut, []wantIssue{{ids["error"], "open"}, {ids["gap"], "fixed"}, {ids["friction"], "open"}, {ids["quality"], "open"}}, 4, false, 0)
	return ids
}

type wantIssue struct {
	id, status string
}

func assertIssuePage(t *testing.T, label string, got ListRecartoIssuesOutput, want []wantIssue, total int, hasMore bool, nextOffset int) {
	t.Helper()
	if got.Issues == nil {
		t.Fatalf("%s: issues is nil, want non-nil array", label)
	}
	if len(got.Issues) != len(want) || got.Count != len(want) {
		t.Fatalf("%s: len(issues)=%d count=%d, want %d (%+v)", label, len(got.Issues), got.Count, len(want), got)
	}
	for i, w := range want {
		if got.Issues[i].ID != w.id || got.Issues[i].Status != w.status {
			t.Fatalf("%s: issue[%d] = %s/%s, want %s/%s", label, i, got.Issues[i].ID, got.Issues[i].Status, w.id, w.status)
		}
	}
	if got.Total != total || got.HasMore != hasMore || got.NextOffset != nextOffset {
		t.Fatalf("%s: total=%d has_more=%v next_offset=%d, want %d/%v/%d", label, got.Total, got.HasMore, got.NextOffset, total, hasMore, nextOffset)
	}
}

func verifyListPagination(t *testing.T, session *sdk.ClientSession, ids map[string]string) {
	t.Helper()
	type page struct {
		status  string
		limit   int
		offset  int
		want    []wantIssue
		total   int
		hasMore bool
		next    int
	}
	for _, chain := range [][]page{
		{
			{"all", 3, 0, []wantIssue{{ids["error"], "open"}, {ids["gap"], "fixed"}, {ids["friction"], "open"}}, 4, true, 3},
			{"all", 3, 3, []wantIssue{{ids["quality"], "open"}}, 4, false, 0},
		},
		{
			{"", 1, 0, []wantIssue{{ids["error"], "open"}}, 3, true, 1},
			{"", 1, 1, []wantIssue{{ids["friction"], "open"}}, 3, true, 2},
			{"", 1, 2, []wantIssue{{ids["quality"], "open"}}, 3, false, 0},
		},
		{
			{"", 3, 100, []wantIssue{}, 3, false, 0},
		},
	} {
		offset := chain[0].offset
		for _, p := range chain {
			if offset != p.offset {
				t.Fatalf("continuation offset = %d, want %d", offset, p.offset)
			}
			args := map[string]any{"limit": p.limit, "offset": offset}
			if p.status != "" {
				args["status"] = p.status
			}
			got := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", args))
			assertIssuePage(t, fmt.Sprintf("status=%q limit=%d offset=%d", p.status, p.limit, offset), got, p.want, p.total, p.hasMore, p.next)
			offset = got.NextOffset
		}
	}
}

func verifyListErrors(t *testing.T, session *sdk.ClientSession) {
	t.Helper()
	for _, badArgs := range []map[string]any{
		{"status": "bogus"},
		{"limit": -1},
		{"offset": -5},
	} {
		assertToolError(t, fmt.Sprintf("args %+v", badArgs), callTriageTool(t, session, "list_recarto_issues", badArgs))
	}

	brokenDir := filepath.Join(t.TempDir(), "broken")
	if err := os.MkdirAll(brokenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, issueInboxDir), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	brokenSrv := New("sync-key", brokenDir, WithTriageKey("maintainer-key"))
	t.Cleanup(func() { closeTriageResource(t, brokenSrv) })
	brokenClient, brokenBase := unixHTTPClient(t, brokenSrv.Handler())
	brokenSession := connectTriageMCP(t, brokenClient, brokenBase, "maintainer-key", "")
	assertToolError(t, "broken inbox", callTriageTool(t, brokenSession, "list_recarto_issues", map[string]any{}))
}

func assertToolError(t *testing.T, label string, res *sdk.CallToolResult) {
	t.Helper()
	if res == nil || !res.IsError {
		t.Fatalf("%s: want tool error result, got %+v", label, res)
	}
	for _, c := range res.Content {
		if txt, ok := c.(*sdk.TextContent); ok && strings.TrimSpace(txt.Text) != "" {
			return
		}
	}
	t.Fatalf("%s: tool error has no error text: %+v", label, res.Content)
}

func TestTriageMCPGetResolveRestartAndRecurrence(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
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
	var mainID, scratchID string

	// The first server and session must be fully closed before the same data
	// directory is reopened, including when an assertion fails.
	if !t.Run("before restart", func(t *testing.T) {
		srv1 := New("sync-key", dataDir, WithTriageKey("maintainer-key"))
		srv1.clk = clk
		t.Cleanup(func() { closeTriageResource(t, srv1) })
		client1, base1 := unixHTTPClient(t, srv1.Handler())
		session1 := connectTriageMCP(t, client1, base1, "maintainer-key", "")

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
		mainID, scratchID = listOut.Issues[0].ID, listOut.Issues[1].ID

		verifyGetBeforeResolve(t, session1, mainID, scratchID, occ1)

		clk.Advance(time.Minute)
		resFix := decodeToolResult[ResolveRecartoIssueOutput](t, callTriageTool(t, session1, "resolve_recarto_issue", map[string]any{
			"id":      mainID,
			"fix_ref": "commit deadbeef",
		}))
		if resFix.Outcome != "resolved" || resFix.Status != "fixed" || resFix.FixRef != "commit deadbeef" {
			t.Fatalf("resolve = %+v, want resolved with commit deadbeef", resFix)
		}
	}) {
		return
	}

	srv2 := New("sync-key", dataDir, WithTriageKey("maintainer-key"))
	srv2.clk = clk
	t.Cleanup(func() { closeTriageResource(t, srv2) })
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

	submitIssue(t, client, base, "sync-key", occ1)
	if out := decodeToolResult[ListRecartoIssuesOutput](t, callTriageTool(t, session, "list_recarto_issues", map[string]any{})); out.Total != 1 {
		t.Fatalf("retry of accepted occurrence_id opened a new report: %+v", out)
	}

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

func TestListIssuePageResolutionDuringRead(t *testing.T) {
	ctx := context.Background()
	srv := New("sync-key", filepath.Join(t.TempDir(), "data"), WithTriageKey("maintainer-key"))
	srv.clk = clock.NewFake(time.UnixMilli(1_700_000_000_000))
	t.Cleanup(func() { closeTriageResource(t, srv) })
	inbox, err := srv.issueInbox()
	if err != nil {
		t.Fatal(err)
	}
	occ, err := inbox.eng.RecordFeedbackOccurrence(ctx, "occ-race-1", occurrenceToNewMemory(syncwire.IssueOccurrence{
		OccurrenceID: "occ-race-1",
		SignalType:   "error",
		Title:        "list races with resolution",
		Detail:       "A report resolved while a list request runs must appear once.",
	}))
	if err != nil {
		t.Fatal(err)
	}

	// Resolving after the read returned but before the caller sees the records
	// is where a split open/fixed read would also pick up the fixed row.
	resolved := false
	racingList := func(ctx context.Context, f memory.ListFilter) ([]*memory.Record, error) {
		recs, err := inbox.eng.List(ctx, f)
		if err != nil || resolved {
			return recs, err
		}
		resolved = true
		res, err := inbox.eng.ResolveFeedbackWithResult(ctx, occ.IssueID, "commit abc123")
		if err != nil {
			return nil, err
		}
		if res.Status != memory.FeedbackResolved {
			t.Fatalf("resolve during read = %+v, want resolved", res)
		}
		return recs, nil
	}

	first, err := listIssuePage(ctx, racingList, "all", 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertIssuePage(t, "during resolution", first, []wantIssue{{occ.IssueID, "open"}}, 1, false, 0)
	if first.Issues[0].Count != 1 {
		t.Fatalf("count = %d, want 1", first.Issues[0].Count)
	}

	second, err := listIssuePage(ctx, inbox.eng.List, "all", 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertIssuePage(t, "after resolution", second, []wantIssue{{occ.IssueID, "fixed"}}, 1, false, 0)
}
