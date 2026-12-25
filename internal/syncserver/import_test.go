package syncserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/syncwire"
)

// importArchive builds a minimal recarto-export/v1 NDJSON archive (header +
// entries) and gzip-compresses it, mirroring what internal/fullexport writes.
func importArchive(t *testing.T, entries []syncwire.ExportEntry) []byte {
	t.Helper()
	var sb strings.Builder
	header, _ := json.Marshal(syncwire.ExportHeader{Format: syncwire.ExportFormat})
	sb.Write(header)
	sb.WriteByte('\n')
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(line)
		sb.WriteByte('\n')
	}
	return gzipCompress(t, []byte(sb.String()))
}

func doImport(t *testing.T, client *http.Client, base, bearer string, entries []syncwire.ExportEntry) *http.Response {
	t.Helper()
	body := importArchive(t, entries)
	req, err := http.NewRequest(http.MethodPost, base+"/v1/import", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestImportAppliesEntriesAcrossRepos(t *testing.T) {
	client, base := testServer(t, "s3cret")

	entries := []syncwire.ExportEntry{
		{RepoKey: "repoA", Record: syncwire.Record{ID: "a1", Kind: "learning", Title: "t", Body: "a full-history learning from repo A", CreatedAt: 100, UpdatedAt: 100}},
		{RepoKey: "repoB", Record: syncwire.Record{ID: "b1", Kind: "decision", Title: "t", Body: "a full-history decision from repo B", CreatedAt: 200, UpdatedAt: 200}},
	}
	resp := doImport(t, client, base, "s3cret", entries)
	defer func() { _ = resp.Body.Close() }() // closing a read body loses nothing
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var ir syncwire.ImportResponse
	if err := json.NewDecoder(resp.Body).Decode(&ir); err != nil {
		t.Fatal(err)
	}
	if ir.TotalEntries != 2 || ir.TotalAccepted != 2 {
		t.Fatalf("import response = %+v, want 2/2", ir)
	}
	if ir.Repos["repoA"].Accepted != 1 || ir.Repos["repoB"].Accepted != 1 {
		t.Fatalf("per-repo stats = %+v, want 1 accepted each", ir.Repos)
	}

	for key, wantBody := range map[string]string{
		"repoA": "a full-history learning from repo A",
		"repoB": "a full-history decision from repo B",
	} {
		respC := doReq(t, client, http.MethodGet, base+"/v1/repos/"+key+"/changes?since=0", "s3cret", nil)
		var cr syncwire.ChangesResponse
		if err := json.NewDecoder(respC.Body).Decode(&cr); err != nil {
			t.Fatal(err)
		}
		if err := respC.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if len(cr.Records) != 1 || cr.Records[0].Body != wantBody {
			t.Fatalf("repo %s changes = %+v, want body %q", key, cr.Records, wantBody)
		}
	}
}

func TestImportIsIdempotent(t *testing.T) {
	client, base := testServer(t, "s3cret")
	entries := []syncwire.ExportEntry{
		{RepoKey: "repoA", Record: syncwire.Record{ID: "a1", Kind: "learning", Title: "t", Body: "idempotent import body", CreatedAt: 100, UpdatedAt: 100}},
	}

	resp := doImport(t, client, base, "s3cret", entries)
	var first syncwire.ImportResponse
	if err := json.NewDecoder(resp.Body).Decode(&first); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if first.TotalAccepted != 1 {
		t.Fatalf("first import accepted = %d, want 1", first.TotalAccepted)
	}

	resp = doImport(t, client, base, "s3cret", entries)
	var second syncwire.ImportResponse
	if err := json.NewDecoder(resp.Body).Decode(&second); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if second.TotalAccepted != 0 {
		t.Fatalf("re-importing an identical archive must accept 0, got %d", second.TotalAccepted)
	}

	respC := doReq(t, client, http.MethodGet, base+"/v1/repos/repoA/changes?since=0", "s3cret", nil)
	defer func() { _ = respC.Body.Close() }() // closing a read body loses nothing
	var cr syncwire.ChangesResponse
	if err := json.NewDecoder(respC.Body).Decode(&cr); err != nil {
		t.Fatal(err)
	}
	if len(cr.Records) != 1 {
		t.Fatalf("changes after re-import = %+v, want exactly 1 record", cr.Records)
	}
}

func TestImportTombstoneDeletesAndDoesNotResurrect(t *testing.T) {
	client, base := testServer(t, "s3cret")

	insert := []syncwire.ExportEntry{
		{RepoKey: "repoA", Record: syncwire.Record{ID: "a1", Kind: "learning", Title: "t", Body: "will be deleted via import", CreatedAt: 100, UpdatedAt: 100}},
	}
	resp := doImport(t, client, base, "s3cret", insert)
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	tomb := []syncwire.ExportEntry{
		{RepoKey: "repoA", Record: syncwire.Record{ID: "a1", Deleted: true, UpdatedAt: 200}},
	}
	resp = doImport(t, client, base, "s3cret", tomb)
	var ir syncwire.ImportResponse
	if err := json.NewDecoder(resp.Body).Decode(&ir); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if ir.TotalAccepted != 1 {
		t.Fatalf("tombstone import accepted = %d, want 1", ir.TotalAccepted)
	}

	respC := doReq(t, client, http.MethodGet, base+"/v1/repos/repoA/changes?since=0", "s3cret", nil)
	var cr syncwire.ChangesResponse
	if err := json.NewDecoder(respC.Body).Decode(&cr); err != nil {
		t.Fatal(err)
	}
	if err := respC.Body.Close(); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range cr.Records {
		if r.ID == "a1" {
			found = true
			if !r.Deleted {
				t.Fatalf("expected a1 to be a tombstone: %+v", r)
			}
		}
	}
	if !found {
		t.Fatalf("tombstone must appear in changes: %+v", cr.Records)
	}

	// An older, stale non-deleted re-import (e.g. from a second, out-of-date
	// archive) must not resurrect the memory.
	stale := []syncwire.ExportEntry{
		{RepoKey: "repoA", Record: syncwire.Record{ID: "a1", Kind: "learning", Title: "t", Body: "stale resurrection attempt", CreatedAt: 100, UpdatedAt: 150}},
	}
	resp = doImport(t, client, base, "s3cret", stale)
	var ir2 syncwire.ImportResponse
	if err := json.NewDecoder(resp.Body).Decode(&ir2); err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if ir2.TotalAccepted != 0 {
		t.Fatalf("stale non-deleted re-import must not resurrect (accepted should be 0), got %d", ir2.TotalAccepted)
	}
}

func TestImportRequiresAuth(t *testing.T) {
	client, base := testServer(t, "s3cret")
	for _, bearer := range []string{"", "wrong"} {
		resp := doImport(t, client, base, bearer, nil)
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("bearer=%q: status = %d, want 401", bearer, resp.StatusCode)
		}
	}
}

func TestImportRejectsInvalidRepoKey(t *testing.T) {
	client, base := testServer(t, "s3cret")
	entries := []syncwire.ExportEntry{
		{RepoKey: "bad!key", Record: syncwire.Record{ID: "a1", Kind: "learning", Title: "t", Body: "should never apply", CreatedAt: 100, UpdatedAt: 100}},
	}
	resp := doImport(t, client, base, "s3cret", entries)
	defer func() { _ = resp.Body.Close() }() // closing a read body loses nothing
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid repo_key: status = %d, want 400", resp.StatusCode)
	}
}

func TestImportSkipsFeedbackReservedKeyLikeAnyOtherRepo(t *testing.T) {
	client, base := testServer(t, "s3cret")
	entries := []syncwire.ExportEntry{
		{RepoKey: "_recarto_feedback", Record: syncwire.Record{ID: "fb1", Kind: "feedback", Title: "t", Body: "a recarto issue report", CreatedAt: 100, UpdatedAt: 100}},
	}
	resp := doImport(t, client, base, "s3cret", entries)
	defer func() { _ = resp.Body.Close() }() // closing a read body loses nothing
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var ir syncwire.ImportResponse
	if err := json.NewDecoder(resp.Body).Decode(&ir); err != nil {
		t.Fatal(err)
	}
	if ir.TotalAccepted != 1 {
		t.Fatalf("import response = %+v, want 1 accepted", ir)
	}
}

// TestRequestBodyErrorStatusMapsMaxBytesErrorTo413 pins the fix for a gap where a
// compressed request body over maxImportWireBytes surfaced from
// http.MaxBytesReader mid-stream (inside fullexport.Read, not just up front
// in gzipRequestBody) as *http.MaxBytesError, and previously fell through
// requestBodyErrorStatus's default case to 500 instead of the correct 413.
func TestRequestBodyErrorStatusMapsMaxBytesErrorTo413(t *testing.T) {
	status, _ := requestBodyErrorStatus(&http.MaxBytesError{Limit: maxImportWireBytes})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 for *http.MaxBytesError", status)
	}

	status, _ = requestBodyErrorStatus(fmt.Errorf("wrapped: %w", &http.MaxBytesError{Limit: maxImportWireBytes}))
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 for a wrapped *http.MaxBytesError", status)
	}

	status, _ = requestBodyErrorStatus(errBadRepoKey)
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for errBadRepoKey", status)
	}

	status, _ = requestBodyErrorStatus(errDecompressedTooLarge)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 for errDecompressedTooLarge", status)
	}

	status, _ = requestBodyErrorStatus(errors.New("some unexpected failure"))
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a rejected request body", status)
	}
}

// TestImportOversizedDecompressedBodyAppliesNothing pins the fix for a gap
// where an over-limit archive's entries preceding the cutoff were already
// applied to their stores before fullexport.Read's scan discovered the
// decompressed size violation and handleImport returned 413 — a partial,
// silently-committed import masquerading as a rejected one. handleImport now
// spools the whole bounded body into memory (io.ReadAll) before applying any
// entry, so an over-limit archive is rejected atomically: nothing it
// contains — not even entries earlier in the stream — is ever applied.
//
// doImport is called directly (bypassing the requireKey/rateLimit
// middleware, irrelevant here) with a deliberately tiny decompressed limit,
// so the test archive can stay small and fast rather than needing to exceed
// the real 256MB maxImportBytes.
func TestImportOversizedDecompressedBodyAppliesNothing(t *testing.T) {
	srv := New("s3cret", filepath.Join(t.TempDir(), "data"))
	t.Cleanup(func() { _ = srv.Close() })

	entries := []syncwire.ExportEntry{
		{RepoKey: "repoA", Record: syncwire.Record{ID: "a1", Kind: "learning", Title: "t", Body: "small entry that must not survive a rejected import", CreatedAt: 100, UpdatedAt: 100}},
		{RepoKey: "repoA", Record: syncwire.Record{ID: "a2", Kind: "learning", Title: "t", Body: strings.Repeat("x", 1<<20), CreatedAt: 200, UpdatedAt: 200}},
	}
	body := importArchive(t, entries)

	req := httptest.NewRequest(http.MethodPost, "/v1/import", bytes.NewReader(body))
	req.Header.Set("Content-Encoding", "gzip")
	rec := httptest.NewRecorder()

	const tinyDecompressedLimit = 512 // far smaller than the archive's ~1MB decompressed size
	srv.doImport(rec, req, int64(len(body))+1, tinyDecompressedLimit)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}

	client, base := unixHTTPClient(t, srv.Handler())
	resp := doReq(t, client, http.MethodGet, base+"/v1/repos/repoA/changes?since=0", "s3cret", nil)
	defer func() { _ = resp.Body.Close() }() // closing a read body loses nothing
	var cr syncwire.ChangesResponse
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		t.Fatal(err)
	}
	if len(cr.Records) != 0 {
		t.Fatalf("changes after a rejected oversized import = %+v, want none: a rejected import must not partially apply", cr.Records)
	}
}

func TestImportBypassesSecretFilter(t *testing.T) {
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	client, base := testServer(t, "s3cret")

	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	passphrase := "Correct Horse Battery Staple 29!"
	entries := []syncwire.ExportEntry{
		{
			RepoKey: "repoA",
			Record: syncwire.Record{
				ID:        "secret-import-1",
				Kind:      "learning",
				Title:     "historical",
				Body:      "legacy token " + gh,
				Extra:     map[string]any{"root_cause": `password = "` + passphrase + `"`},
				CreatedAt: 100,
				UpdatedAt: 100,
				Votes: []syncwire.Vote{
					{SessionID: "s1", Verdict: "outdated", Reason: "rotated " + gh, At: 150},
				},
			},
		},
	}
	resp := doImport(t, client, base, "s3cret", entries)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var ir syncwire.ImportResponse
	if err := json.NewDecoder(resp.Body).Decode(&ir); err != nil {
		t.Fatal(err)
	}
	if ir.TotalAccepted != 1 {
		t.Fatalf("import response = %+v, want TotalAccepted=1", ir)
	}
}

func TestImportRejectsMalformedTailBeforeApplyingAnyPage(t *testing.T) {
	const first = `{"repo_key":"project","record":{"id":"m1","kind":"learning","body":"Observe commit order","updated_at":1}}`
	for name, tail := range map[string]string{
		"invalid id":         `{"repo_key":"second","record":{"id":"  ","deleted":true}}`,
		"bad repo":           `{"repo_key":"../other","record":{"id":"m2","kind":"learning"}}`,
		"unsupported status": `{"repo_key":"second","record":{"id":"m2","kind":"learning","status":"missing"}}`,
		"truncated":          `{"repo_key":"second","record":`,
		"wrong type":         `{"repo_key":5}`,
		"bad vote":           `{"repo_key":"second","record":{"id":"m2","kind":"learning","votes":[{"session_id":"s","verdict":"other"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			s, rs := changeServer(t)
			archive := strings.Repeat(first+"\n", 520) + tail + "\n"
			r := httptest.NewRequest(http.MethodPost, "/v1/import", strings.NewReader(archive))
			w := httptest.NewRecorder()
			s.handleImport(w, r)
			if w.Code != http.StatusBadRequest {
				t.Errorf("status: %d, want 400: %.100s", w.Code, w.Body.String())
			}
			checkEmptyPage(t, rs)
		})
	}
}

func TestImportSpansPagesAndRevisitsAProject(t *testing.T) {
	s, rs := changeServer(t)
	var entries []syncwire.ExportEntry
	for i := range 505 {
		entries = append(entries, syncwire.ExportEntry{RepoKey: "project", Record: syncwire.Record{ID: fmt.Sprint("gone", i), Deleted: true, UpdatedAt: 100}})
	}
	entries = append(entries, syncwire.ExportEntry{RepoKey: "other", Record: syncwire.Record{ID: "last", Kind: "decision", Body: "Also sent to another project"}})
	entries = append(entries, entries[0])
	data := importArchive(t, entries)
	for _, want := range []int{506, 0} {
		req := httptest.NewRequest(http.MethodPost, "/v1/import", bytes.NewReader(data))
		req.Header.Set("Content-Encoding", "gzip")
		w := httptest.NewRecorder()
		s.handleImport(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status: %d: %s", w.Code, w.Body.String())
		}
		var resp syncwire.ImportResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.TotalEntries != 507 || resp.TotalAccepted != want || len(resp.Repos) != 2 || resp.Repos["project"].Entries != 506 ||
			resp.Repos["project"].Accepted != max(0, want-1) || resp.Repos["other"].Accepted != min(want, 1) {
			t.Fatalf("invalid stats: %+v", resp)
		}
	}
	page, err := rs.readChanges(t.Context(), 0, 600)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 505 || page.Cursor != 505 {
		t.Fatalf("stats cursor=%d entries=%d", page.Cursor, len(page.Records))
	}
}
