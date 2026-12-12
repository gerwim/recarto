package syncserver

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/syncwire"
)

func postGzipJSON(t *testing.T, client *http.Client, url, bearer string, payload any) *http.Response {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestPostIssueAuthAndWriteOnlyIsolation(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	srv := New("sync-key", dataDir)
	t.Cleanup(func() { _ = srv.Close() })
	client, base := unixHTTPClient(t, srv.Handler())

	occ := syncwire.IssueOccurrence{
		OccurrenceID:   "occ-auth-1",
		SignalType:     "error",
		Title:          "search_content panicked on empty glob",
		Detail:         "Calling search_content with an empty glob panicked instead of returning empty.",
		Tool:           "search_content",
		Severity:       "high",
		SourceRepos:    []string{"proj-a"},
		RecartoVersion: "1.9.0",
	}

	// Missing or wrong key gets 401 before opening the inbox.
	for _, bearer := range []string{"", "wrong-key"} {
		resp := postGzipJSON(t, client, base+"/v1/issues", bearer, occ)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("bearer %q: status = %d, want 401", bearer, resp.StatusCode)
		}
	}

	// Normal sync key submits successfully and receives only {"accepted": true}.
	resp := postGzipJSON(t, client, base+"/v1/issues", "sync-key", occ)
	rawBody, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/issues status = %d, want 200 (%s)", resp.StatusCode, string(rawBody))
	}
	var fields map[string]any
	if err := json.Unmarshal(rawBody, &fields); err != nil {
		t.Fatalf("decode response: %v (%s)", err, string(rawBody))
	}
	if len(fields) != 1 || fields["accepted"] != true {
		t.Fatalf("response leaked extra fields or unaccepted: %s", string(rawBody))
	}

	// Non-POST methods on /v1/issues return 405; subpaths return 404.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		r := doReq(t, client, method, base+"/v1/issues", "sync-key", nil)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /v1/issues status = %d, want 405", method, r.StatusCode)
		}
	}
	r404 := doReq(t, client, http.MethodGet, base+"/v1/issues/some-id", "sync-key", nil)
	_ = r404.Body.Close()
	if r404.StatusCode != http.StatusNotFound {
		t.Errorf("GET /v1/issues/some-id status = %d, want 404", r404.StatusCode)
	}

	// Normal sync key cannot access central inbox via /v1/repos/.issue-inbox or /v1/import.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		r := doReq(t, client, method, base+"/v1/repos/.issue-inbox/changes", "sync-key", []byte(`{"records":[]}`))
		_ = r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Errorf("%s /v1/repos/.issue-inbox/changes status = %d, want 400", method, r.StatusCode)
		}
	}

	// Bulk import targeting .issue-inbox is rejected with 400.
	importLine, _ := json.Marshal(syncwire.ExportEntry{
		RepoKey: ".issue-inbox",
		Record:  syncwire.Record{ID: "injected-1", Kind: "feedback", Title: "x", Body: "y", Status: "resolved", CreatedAt: 1, UpdatedAt: 2},
	})
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(append(importLine, '\n'))
	_ = gw.Close()
	impReq, _ := http.NewRequest(http.MethodPost, base+"/v1/import", bytes.NewReader(gzBuf.Bytes()))
	impReq.Header.Set("Authorization", "Bearer sync-key")
	impReq.Header.Set("Content-Type", "application/x-ndjson")
	impReq.Header.Set("Content-Encoding", "gzip")
	impResp, err := client.Do(impReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = impResp.Body.Close()
	if impResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /v1/import for .issue-inbox status = %d, want 400", impResp.StatusCode)
	}

	// Pulling /v1/repos/_recarto_feedback/changes sees 0 records (isolated from .issue-inbox).
	fbResp := doReq(t, client, http.MethodGet, base+"/v1/repos/"+feedback.StoreID+"/changes?since=0", "sync-key", nil)
	var changes syncwire.ChangesResponse
	if err := json.NewDecoder(fbResp.Body).Decode(&changes); err != nil {
		t.Fatal(err)
	}
	_ = fbResp.Body.Close()
	if len(changes.Records) != 0 {
		t.Fatalf("_recarto_feedback changes leaked %d central issue records", len(changes.Records))
	}

	// Pushing a tombstone or edit to _recarto_feedback does not alter central inbox.
	inbox, err := srv.issueInbox()
	if err != nil {
		t.Fatal(err)
	}
	central, err := inbox.eng.List(context.Background(), memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil || len(central) != 1 {
		t.Fatalf("central inbox records = %d (err=%v), want 1", len(central), err)
	}
	tombBody, _ := json.Marshal(syncwire.PushRequest{
		Records: []syncwire.Record{{ID: central[0].ID, Deleted: true, UpdatedAt: central[0].UpdatedAt + 100}},
	})
	tombResp := doReq(t, client, http.MethodPost, base+"/v1/repos/"+feedback.StoreID+"/changes", "sync-key", tombBody)
	_ = tombResp.Body.Close()
	if tombResp.StatusCode != http.StatusOK {
		t.Fatalf("push tombstone to _recarto_feedback status = %d, want 200", tombResp.StatusCode)
	}
	stillThere, err := inbox.eng.GetByID(context.Background(), central[0].ID)
	if err != nil || stillThere == nil || stillThere.Status != "active" {
		t.Fatalf("central inbox report affected by _recarto_feedback push: %+v (err=%v)", stillThere, err)
	}
}

func TestPostIssueValidationLimitsAndSecrets(t *testing.T) {
	client, base := testServer(t, "sync-key")

	// 400 on invalid fields.
	badCases := []syncwire.IssueOccurrence{
		{SignalType: "error", Title: "t", Detail: "d"},                       // missing occurrence_id
		{OccurrenceID: "o1", SignalType: "bug", Title: "t", Detail: "d"},     // invalid signal_type
		{OccurrenceID: "o2", SignalType: "error", Title: "", Detail: "d"},    // blank title
		{OccurrenceID: "o3", SignalType: "error", Title: "t", Detail: "   "}, // blank detail
	}
	for i, tc := range badCases {
		resp := postGzipJSON(t, client, base+"/v1/issues", "sync-key", tc)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("case %d: status = %d, want 400", i, resp.StatusCode)
		}
	}

	// 422 on secret-bearing payload.
	secretResp := postGzipJSON(t, client, base+"/v1/issues", "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-secret",
		SignalType:   "error",
		Title:        "auth failed",
		Detail:       "token ghp_1234567890abcdefghijklmnopqrstuvwxyz failed",
	})
	secretBody, _ := io.ReadAll(secretResp.Body)
	_ = secretResp.Body.Close()
	if secretResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("secret payload status = %d, want 422 (%s)", secretResp.StatusCode, string(secretBody))
	}
	if strings.Contains(string(secretBody), "ghp_1234567890") {
		t.Fatalf("422 error echoed secret value: %s", string(secretBody))
	}

	// 413 on oversized decompressed body (> 4 MiB).
	bigOcc := syncwire.IssueOccurrence{
		OccurrenceID: "occ-big",
		SignalType:   "error",
		Title:        "huge detail",
		Detail:       strings.Repeat("a", maxIssueDecompressedBytes+1024),
	}
	bigResp := postGzipJSON(t, client, base+"/v1/issues", "sync-key", bigOcc)
	_ = bigResp.Body.Close()
	if bigResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized decompressed payload status = %d, want 413", bigResp.StatusCode)
	}
}

func TestCentralInboxDurabilityAcrossRestartAndProjectSyncPreserved(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	srv1 := New("sync-key", dataDir)
	client1, base1 := unixHTTPClient(t, srv1.Handler())

	// Submit two occurrences of the same issue from two projects.
	for _, occ := range []syncwire.IssueOccurrence{
		{
			OccurrenceID:   "occ-r1",
			SignalType:     "friction",
			Title:          "trace_call_path omits interface implementations",
			Detail:         "Running trace_call_path on an interface method skips concrete implementations.",
			Tool:           "trace_call_path",
			SourceRepos:    []string{"repo-alpha"},
			RecartoVersion: "1.9.0",
		},
		{
			OccurrenceID:   "occ-r2",
			SignalType:     "friction",
			Title:          "trace_call_path omits interface implementations",
			Detail:         "Running trace_call_path on an interface method skips concrete implementations.",
			Severity:       "medium",
			SourceRepos:    []string{"repo-beta"},
			RecartoVersion: "1.9.0",
		},
	} {
		resp := postGzipJSON(t, client1, base1+"/v1/issues", "sync-key", occ)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("submit %s: status = %d, want 200", occ.OccurrenceID, resp.StatusCode)
		}
	}

	// Also push an ordinary project bug memory with a rating vote on a normal repo bucket.
	bugRec := syncwire.Record{
		ID:        "bug-1",
		Kind:      string(memory.KindBug),
		Title:     "nil deref in parser",
		Body:      "nil deref when input is empty",
		Status:    "active",
		CreatedAt: 1000,
		UpdatedAt: 1000,
		Votes:     []syncwire.Vote{{SessionID: "sess-1", Verdict: "verified", At: 1001}},
	}
	pushResp := postGzipJSON(t, client1, base1+"/v1/repos/proj1234/changes", "sync-key", syncwire.PushRequest{Records: []syncwire.Record{bugRec}})
	_ = pushResp.Body.Close()
	if pushResp.StatusCode != http.StatusOK {
		t.Fatalf("project bug push status = %d, want 200", pushResp.StatusCode)
	}

	// Resolve the central issue before restart to verify fix history survives restart too.
	inbox1, err := srv1.issueInbox()
	if err != nil {
		t.Fatal(err)
	}
	list1, err := inbox1.eng.List(context.Background(), memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil || len(list1) != 1 {
		t.Fatalf("central issues before restart = %d (err=%v), want 1", len(list1), err)
	}
	origID := list1[0].ID
	if ok, err := inbox1.eng.ResolveFeedback(context.Background(), origID, "fixed in def5678"); err != nil || !ok {
		t.Fatalf("ResolveFeedback = (%v, %v)", ok, err)
	}

	// Restart the server on the same dataDir.
	if err := srv1.Close(); err != nil {
		t.Fatal(err)
	}
	srv2 := New("sync-key", dataDir)
	t.Cleanup(func() { _ = srv2.Close() })
	client2, base2 := unixHTTPClient(t, srv2.Handler())

	// Retry occ-r1 after restart + fix: must be idempotent no-op.
	retryResp := postGzipJSON(t, client2, base2+"/v1/issues", "sync-key", syncwire.IssueOccurrence{
		OccurrenceID: "occ-r1",
		SignalType:   "friction",
		Title:        "trace_call_path omits interface implementations",
		Detail:       "Running trace_call_path on an interface method skips concrete implementations.",
		SourceRepos:  []string{"repo-gamma"},
	})
	_ = retryResp.Body.Close()
	if retryResp.StatusCode != http.StatusOK {
		t.Fatalf("retry after restart status = %d, want 200", retryResp.StatusCode)
	}

	inbox2, err := srv2.issueInbox()
	if err != nil {
		t.Fatal(err)
	}
	gotOrig, err := inbox2.eng.GetByID(context.Background(), origID)
	if err != nil || gotOrig == nil {
		t.Fatalf("GetByID(%s) after restart: %v", origID, err)
	}
	if gotOrig.Status != "resolved" || gotOrig.ReinforcementCount != 1 || gotOrig.Extra["resolution_note"] != "fixed in def5678" {
		t.Fatalf("resolved report after restart = (status=%s count=%d note=%v)", gotOrig.Status, gotOrig.ReinforcementCount, gotOrig.Extra["resolution_note"])
	}
	activeAfter, err := inbox2.eng.List(context.Background(), memory.ListFilter{Kind: memory.KindFeedback, Status: "active"})
	if err != nil || len(activeAfter) != 0 {
		t.Fatalf("active central issues after idempotent retry = %d (err=%v), want 0", len(activeAfter), err)
	}
	resolvedAfter, err := inbox2.eng.List(context.Background(), memory.ListFilter{Kind: memory.KindFeedback, Status: "resolved"})
	if err != nil || len(resolvedAfter) != 1 {
		t.Fatalf("resolved central issues after idempotent retry = %d (err=%v), want 1", len(resolvedAfter), err)
	}

	// Ordinary project bug + vote still pulls cleanly after restart.
	pullResp := doReq(t, client2, http.MethodGet, base2+"/v1/repos/proj1234/changes?since=0", "sync-key", nil)
	var changes syncwire.ChangesResponse
	if err := json.NewDecoder(pullResp.Body).Decode(&changes); err != nil {
		t.Fatal(err)
	}
	_ = pullResp.Body.Close()
	if len(changes.Records) != 1 || changes.Records[0].ID != "bug-1" || len(changes.Records[0].Votes) != 1 {
		t.Fatalf("project bug sync records = %+v, want bug-1 with 1 vote", changes.Records)
	}
}

func TestOccurrenceOptionalFieldsMatchFeedbackOptionalKeys(t *testing.T) {
	occ := syncwire.IssueOccurrence{
		SignalType: "error", Title: "t", Detail: "d",
		Severity: "high", Tool: "recall_memory", Repro: "r", SuggestedFix: "f",
		SourceRepoID: "id", SourceRepoName: "name", RecartoVersion: "v1",
	}
	fields := occurrenceOptionalFields(occ)
	if len(fields) != len(memory.FeedbackOptionalKeys) {
		t.Fatalf("occurrenceOptionalFields has %d keys, memory.FeedbackOptionalKeys has %d", len(fields), len(memory.FeedbackOptionalKeys))
	}
	extra := occurrenceToNewMemory(occ).Extra
	for _, k := range memory.FeedbackOptionalKeys {
		if fields[k] == "" {
			t.Errorf("key %q has no occurrence field", k)
		}
		if extra[k] != fields[k] {
			t.Errorf("Extra[%q] = %v, want %q", k, extra[k], fields[k])
		}
	}
}
