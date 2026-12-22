package syncserver

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func changeServer(t testing.TB) (*Server, *repoStore) {
	t.Helper()
	s := New("test", t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	rs, err := s.storeFor("project")
	if err != nil {
		t.Fatal(err)
	}
	return s, rs
}

func seedChangePage(b testing.TB, rs *repoStore) {
	const n = 500
	if _, err := rs.st.DB.Exec(fmt.Sprintf(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<%d)
 INSERT INTO memories(id,kind,title,body,created_at,updated_at)
 SELECT printf('id-%%04d',i),'learning','Memory '||i,'Apply the documented fallback when unavailable',i,i FROM seq;
 INSERT INTO sync_index SELECT id,updated_at,0,updated_at FROM memories;
 INSERT INTO memory_refs(memory_id,ref_type,ref_value) SELECT id,'file','main.go' FROM memories;
 INSERT INTO memory_votes(memory_id,session_id,verdict,reason,at) SELECT id,'s','verified','test',100 FROM memories;`, n)); err != nil {
		b.Fatal(err)
	}
}

func TestChangePagePreservesSequenceAndMetadataAcrossBatches(t *testing.T) {
	_, rs := changeServer(t)
	seedChangePage(t, rs)
	if _, err := rs.st.DB.Exec(`INSERT INTO sync_index VALUES('purged',501,0,500),
  ('gone',502,1,123);
  INSERT INTO memories(id,kind,title,created_at,updated_at) VALUES('last','bug','Final record',1,1);
  INSERT INTO sync_index VALUES('last',503,0,1);`); err != nil {
		t.Fatal(err)
	}
	page, err := rs.readChanges(t.Context(), 0, 502)
	if err != nil {
		t.Fatal(err)
	}
	if page.Cursor != 502 || !page.More || len(page.Records) != 501 {
		t.Fatalf("first page: cursor=%d more=%v len=%d", page.Cursor, page.More, len(page.Records))
	}
	for i, r := range page.Records[:500] {
		if r.ID != fmt.Sprintf("id-%04d", i+1) || len(r.Refs) != 1 || r.Refs[0].Value != "main.go" || len(r.Votes) != 1 || r.Votes[0].Verdict != "verified" {
			t.Fatalf("record %d: %+v", i, r)
		}
	}
	if r := page.Records[500]; !r.Deleted || r.ID != "gone" || r.UpdatedAt != 123 {
		t.Fatalf("tombstone: %+v", r)
	}
	page, err = rs.readChanges(t.Context(), 0, 503)
	if err != nil {
		t.Fatal(err)
	}
	if page.Cursor != 503 || page.More || len(page.Records) != 502 || page.Records[501].ID != "last" {
		t.Fatalf("complete page: cursor=%d more=%v len=%d", page.Cursor, page.More, len(page.Records))
	}
}

func BenchmarkChangePage(b *testing.B) {
	s, rs := changeServer(b)
	seedChangePage(b, rs)
	req := httptest.NewRequest(http.MethodGet, "/v1/repos/project/changes", nil)
	req.SetPathValue("key", "project")
	b.ReportAllocs()
	for b.Loop() {
		w := httptest.NewRecorder()
		s.handleGetChanges(w, req)
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"cursor":500`)) {
			b.Fatalf("response: %.150s", w.Body.String())
		}
	}
}
