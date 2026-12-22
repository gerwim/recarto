package syncserver

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gerwim/recarto/internal/syncwire"
)

func postPage(s *Server, payload []byte, compressed bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/repos/project/changes", bytes.NewReader(payload))
	req.SetPathValue("key", "project")
	if compressed {
		req.Header.Set("Content-Encoding", "gzip")
	}
	w := httptest.NewRecorder()
	s.handlePostChanges(w, req)
	return w
}

func pushPayload(t testing.TB, recs ...syncwire.Record) []byte {
	t.Helper()
	b, err := json.Marshal(syncwire.PushRequest{Records: recs})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkEmptyPage(t *testing.T, rs *repoStore) {
	t.Helper()
	for _, table := range []string{"memories", "sync_index", "memory_tombstones"} {
		var n int
		if err := rs.st.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s has %d rows after failed page", table, n)
		}
	}
}

func TestPushRejectsWholeInvalidPage(t *testing.T) {
	good := syncwire.Record{ID: "first", Kind: "learning", Body: "Prefer exponential backoff", UpdatedAt: 4}
	raw := pushPayload(t, good)
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	corrupt := b.Bytes()
	corrupt[len(corrupt)-8] ^= 0xff
	for _, tc := range []struct {
		name    string
		payload []byte
		gzip    bool
	}{
		{"second JSON document", append(raw, '{', '}'), false},
		{"trailing junk", append(bytes.Clone(raw), '!'), false},
		{"bad checksum", corrupt, true},
		{"missing kind", pushPayload(t, good, syncwire.Record{ID: "second"}), false},
		{"invalid status", pushPayload(t, good, syncwire.Record{ID: "second", Kind: "bug", Status: "unknown"}), false},
		{"invalid ref", pushPayload(t, good, syncwire.Record{ID: "second", Kind: "bug", Refs: []syncwire.Ref{{Type: "bad", Value: "x"}}}), false},
		{"invalid vote", pushPayload(t, good, syncwire.Record{ID: "second", Kind: "bug", Votes: []syncwire.Vote{{SessionID: "s", Verdict: "bad"}}}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rs := changeServer(t)
			w := postPage(s, tc.payload, tc.gzip)
			if w.Code != http.StatusBadRequest {
				t.Errorf("status %d, want 400: %s", w.Code, w.Body)
			}
			checkEmptyPage(t, rs)
		})
	}
}

func TestPushFailedIndexRollsBackEarlierRecords(t *testing.T) {
	s, rs := changeServer(t)
	if _, err := rs.st.DB.Exec(`CREATE TRIGGER fail_second BEFORE INSERT ON sync_index WHEN NEW.memory_id='second'
 BEGIN SELECT RAISE(FAIL,'index failure'); END`); err != nil {
		t.Fatal(err)
	}
	payload := pushPayload(t, syncwire.Record{ID: "first", Kind: "decision", Body: "Prefer exponential backoff"}, syncwire.Record{ID: "second", Deleted: true, UpdatedAt: 200})
	w := postPage(s, payload, false)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
	checkEmptyPage(t, rs)
}

func TestPushIndexesUpdatedAnchorOnlyOnce(t *testing.T) {
	s, _ := changeServer(t)
	rec := syncwire.Record{ID: "a", Kind: "learning", Body: "Follow the stream", UpdatedAt: 100,
		Refs: []syncwire.Ref{{Type: "file", Value: "a.go", AnchorHash: "1111111111111111"}}}
	for i, expected := range []int64{1, 2, 2} {
		if i == 1 {
			rec.Refs[0].AnchorHash = "2222222222222222"
			rec.Votes = []syncwire.Vote{{SessionID: "s", Verdict: "verified", At: 200}}
		}
		w := postPage(s, pushPayload(t, rec), false)
		var resp syncwire.PushResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Cursor != expected {
			t.Errorf("push %d: %+v", i, resp)
		}
	}
}
