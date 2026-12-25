package remotesync

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/syncwire"
)

func mockSyncer(t *testing.T, m *machine, handler http.HandlerFunc) *Syncer {
	t.Helper()
	return m.syncer(t, &http.Client{Transport: handlerRoundTripper{h: handler}}, "project")
}

func TestPullCommitsMemoriesAndCursorTogether(t *testing.T) {
	for _, fail := range []string{"later record", "cursor"} {
		t.Run(fail, func(t *testing.T) {
			m := newMachine(t)
			page := syncwire.ChangesResponse{Cursor: 2, Records: []syncwire.Record{{ID: "first", Kind: "learning", Body: "Check the data model first", UpdatedAt: 5}}}
			if fail == "later record" {
				page.Records = append(page.Records, syncwire.Record{ID: "second", Kind: "invalid"})
			} else if _, err := m.st.DB.Exec(`CREATE TRIGGER reject_cursor BEFORE INSERT ON meta WHEN NEW.key='sync_cursor'
      BEGIN SELECT RAISE(FAIL,'cursor rejected'); END`); err != nil {
				t.Fatal(err)
			}
			s := mockSyncer(t, m, func(w http.ResponseWriter, _ *http.Request) {
				if err := json.NewEncoder(w).Encode(page); err != nil {
					t.Error(err)
				}
			})
			if err := s.Pull(t.Context()); err == nil {
				t.Error("expected page rejection")
			}
			if c, err := s.getCursor(t.Context()); err != nil || c != 0 {
				t.Errorf("cursor %d, err=%v", c, err)
			}
			if rec, err := m.eng.GetByID(t.Context(), "first"); err != nil || rec != nil {
				t.Fatalf("first record survived page failure: %+v, %v", rec, err)
			}
		})
	}
}

func TestSlowPullCannotOverwriteNewerCursor(t *testing.T) {
	m := newMachine(t)
	received := make(chan struct{})
	resume := make(chan struct{})
	stale := mockSyncer(t, m, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("since") == "0" {
			close(received)
			<-resume
			if _, err := fmt.Fprint(w, `{"records":[{"id":"stale","kind":"learning","body":"obsolete"}],"cursor":1,"more":false}`); err != nil {
				t.Error(err)
			}
			return
		}
		if _, err := fmt.Fprint(w, `{"records":[],"cursor":2,"more":false}`); err != nil {
			t.Error(err)
		}
	})
	fast := mockSyncer(t, m, func(w http.ResponseWriter, _ *http.Request) {
		if _, err := fmt.Fprint(w, `{"records":[{"id":"new","kind":"learning","body":"current"}],"cursor":2,"more":false}`); err != nil {
			t.Error(err)
		}
	})
	result := make(chan error, 1)
	go func() { result <- stale.Pull(t.Context()) }()
	select {
	case <-received:
	case err := <-result:
		t.Fatalf("first pull stopped: %v", err)
	}
	err := fast.Pull(t.Context())
	close(resume)
	if slowErr := <-result; err != nil || slowErr != nil {
		t.Fatalf("pull errors: %v, %v", err, slowErr)
	}
	if c, err := stale.getCursor(t.Context()); err != nil || c != 2 {
		t.Errorf("cursor %d, err=%v", c, err)
	}
	if rec, err := m.eng.GetByID(t.Context(), "stale"); err != nil || rec != nil {
		t.Errorf("stale page applied: %+v, %v", rec, err)
	}
}

func TestPullRejectsStalledOrMalformedPages(t *testing.T) {
	for i, body := range []string{`{"records":[],"cursor":0,"more":true}`, `{"records":[],"cursor":-1,"more":false}`, `{"cursor":9}`, `{"records":[{}],"cursor":0,"more":false}`, `{"records":[],"cursor":1,"more":false}!`} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			m := newMachine(t)
			calls := 0
			s := mockSyncer(t, m, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if calls > 1 {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if _, err := fmt.Fprint(w, body); err != nil {
					t.Error(err)
				}
			})
			if err := s.Pull(t.Context()); err == nil || calls != 1 {
				t.Errorf("calls=%d, err=%v", calls, err)
			}
			if c, err := s.getCursor(t.Context()); err != nil || c != 0 {
				t.Errorf("cursor %d, err=%v", c, err)
			}
		})
	}
}

func TestPushMalformedAcknowledgementLeavesQueueIntact(t *testing.T) {
	for i, body := range []string{`{}`, `null`, `{"cursor":1,"accepted":1}[]`, `{"cursor":1}`, `{"cursor":1,"accepted":2}`} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			m := newMachine(t)
			if _, _, _, err := m.eng.Record(t.Context(), memory.NewMemory{Kind: memory.KindDecision, Body: "Save before closing the session"}); err != nil {
				t.Fatal(err)
			}
			s := mockSyncer(t, m, func(w http.ResponseWriter, _ *http.Request) {
				if _, err := fmt.Fprint(w, body); err != nil {
					t.Error(err)
				}
			})
			if err := s.Push(t.Context()); err == nil {
				t.Error("malformed response accepted")
			}
			if pending, err := m.eng.PendingPush(t.Context()); err != nil || len(pending) != 1 {
				t.Fatalf("pending=%d err=%v", len(pending), err)
			}
		})
	}
}

func TestPushSplitsOversizedBatchesAndRetainsLaterEdits(t *testing.T) {
	m := newMachine(t)
	_, err := m.st.DB.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<223)
 INSERT INTO memories(id,kind,title,body,created_at,updated_at)
 SELECT printf('id-%04d',i),'learning','Memory '||i,'Apply the fallback',i,i FROM seq;
 INSERT INTO memory_sync_outbox SELECT id,updated_at FROM memories;
 INSERT INTO memory_tombstones SELECT 'gone-'||id,updated_at,0 FROM memories;`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	rejected := 0
	s := mockSyncer(t, m, func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var req syncwire.PushRequest
		if err := syncwire.Decode(gz, &req); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if n := len(req.Records); n > pushBatchSize || n == 0 {
			t.Fatalf("invalid batch size %d", n)
		}
		if len(req.Records) > 64 {
			rejected++
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		for _, rec := range req.Records {
			if seen[rec.ID] || rec.Deleted != strings.HasPrefix(rec.ID, "gone-") {
				t.Fatalf("wrong record: %+v", rec)
			}
			seen[rec.ID] = true
			if rec.ID == "id-0001" {
				_, err = m.st.DB.Exec(`UPDATE memory_sync_outbox SET updated_at=1000 WHERE memory_id='id-0001';
      UPDATE memory_tombstones SET deleted_at=1000 WHERE id='gone-id-0001'`)
				if err != nil {
					t.Fatal(err)
				}
			}
			if rec.ID == "gone-id-0001" {
				if _, err = m.st.DB.Exec(`UPDATE memory_tombstones SET deleted_at=2000 WHERE id='gone-id-0001'`); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := json.NewEncoder(w).Encode(syncwire.PushResponse{Cursor: int64(len(seen)), Accepted: len(req.Records)}); err != nil {
			t.Error(err)
		}
	})
	if err := s.Push(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 446 || rejected == 0 {
		t.Fatalf("delivered %d, rejected %d batches", len(seen), rejected)
	}
	if items, err := m.eng.PendingPush(t.Context()); err != nil || len(items) != 1 || items[0].Version != 1000 {
		t.Errorf("pending records: %d, err=%v", len(items), err)
	}
	if tombs, err := m.eng.PendingTombstones(t.Context()); err != nil || len(tombs) != 1 || tombs[0].UpdatedAt != 2000 {
		t.Errorf("pending deletes: %d, err=%v", len(tombs), err)
	}
}
