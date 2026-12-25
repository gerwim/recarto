package graph

import (
	"fmt"
	"strings"
	"testing"
)

func TestTypeMemberOwnershipAndRevision(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const code = `class Gateway {
  int RetryDelay() { return 7; }
  int Retry(int count) { return count; }
  int Retry(string count) { return 5; }
}
class Remote {
  int RetryDelay() { return 21; }
  int PauseUpload() { return 8; }
}`
	e, wt := indexedWorktree(t, map[string][]byte{"Gate.cs": []byte(code)})
	ctx := t.Context()
	owners, err := e.SymbolsNamed(ctx, wt, []string{"Gateway"}, 2)
	if err != nil || len(owners) != 1 {
		t.Fatalf("owners: %v %v", owners, err)
	}
	hit, body, err := e.TypeMember(ctx, wt, owners, "How long is the retry delay?", MaxEvidenceBytes)
	if err != nil || hit.QualifiedName != "Gateway.RetryDelay" || hit.Ref() == "" || hit.Relation != "member" || body.StartLine != 2 || !strings.Contains(body.Text, "return 7;") {
		t.Fatalf("unverified member: %+v %+v %v", hit, body, err)
	}
	absent := func(wt, query string, limit int) {
		t.Helper()
		got, d, err := e.TypeMember(ctx, wt, owners, query, limit)
		if err != nil || got.NodeID != "" || d.Text != "" {
			t.Errorf("%s: unexpected member %v %q %v", query, got, d.Text, err)
		}
	}
	absent(wt, "pause upload", MaxEvidenceBytes)
	absent(wt, "retry count", MaxEvidenceBytes)
	absent(wt, "retry invoice entries", MaxEvidenceBytes)
	absent(wt, "", MaxEvidenceBytes)
	absent(wt, "retry delay", 16)
	absent(t.TempDir(), "retry delay", MaxEvidenceBytes)
	writeFile(t, wt, "Gate.cs", strings.Replace(code, "return 7;", "return 8;", 1))
	absent(wt, "retry delay", MaxEvidenceBytes)
}

// A detached receiver must be in the same file and agree with the
// qualified owner. Same-spelled operations on other types do not count.
func TestTypeMemberDetachedReceiver(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e, wt := indexedWorktree(t, map[string][]byte{
		"pending.go": []byte(`package queue
type Pending struct{}
type Ready struct{}
func (*Pending) DrainQueue() int { return 10 }
func (*Ready) DrainQueue() int { return 20 }
`),
		"other.go": []byte("package queue\nfunc (*Pending) ListWorkers() int { return 0 }\n"),
	})
	ctx := t.Context()
	owners, err := e.SymbolsNamed(ctx, wt, []string{"Pending"}, 2)
	if err != nil || len(owners) != 1 {
		t.Fatalf("owners: %v %v", owners, err)
	}
	hit, body, err := e.TypeMember(ctx, wt, owners, "drain queue", MaxEvidenceBytes)
	if err != nil || hit.QualifiedName != "Pending.DrainQueue" || !strings.Contains(body.Text, "return 10") {
		t.Fatalf("receiver: %+v %+v %v", hit, body, err)
	}
	hit, body, err = e.TypeMember(ctx, wt, owners, "list workers", MaxEvidenceBytes)
	if err != nil || hit.NodeID != "" || body.Text != "" {
		t.Fatalf("cross-file receiver: %+v %q %v", hit, body.Text, err)
	}
}

func TestTypeMemberCompletePhrase(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e, wt := indexedWorktree(t, map[string][]byte{"sensor.py": []byte(`class Sensor:
    def is_active(self):
        return self.n > 0
    def is_connected_to(self, remote):
        return self.connected_to(remote) != 0
    def connected_to(self, remote):
        """Check the connection to a remote host and return its port."""
        return remote.port
    def poll_status(self):
        return self.is_active()
    def is_active_now(self):
        return self.n == 1
`)})
	ctx := t.Context()
	owners, err := e.SymbolsNamed(ctx, wt, []string{"Sensor"}, 2)
	if err != nil || len(owners) != 1 {
		t.Fatalf("owners: %v %v", owners, err)
	}
	for _, tc := range []struct{ query, want string }{
		{"How do I check whether it is active?", "is_active"},
		{"Check whether it is connected to a remote host", "is_connected_to"},
		{"How do I poll status while it is active?", "poll_status"},
		{"How do I check active?", ""},
		{"How do I check whether it is never active?", ""},
		{"Is a disconnected receiver active?", ""},
	} {
		hit, _, err := e.TypeMember(ctx, wt, owners, tc.query, MaxEvidenceBytes)
		if err != nil || hit.Name != tc.want {
			t.Errorf("%s: got %q, %v, want %q", tc.query, hit.Name, err, tc.want)
		}
	}
}

func TestTypeMemberLinkedBodies(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const code = `package queue
type Queue struct{}
func (q Queue) extendTimeout(t int) int { return 2*t }
func (q Queue) timeout(t int) int {
	if t > 0 { return q.extendTimeout(t) }
	return -1
}
func (q Queue) writePendingMessage() { println("pending message") }
func (q Queue) runBatch() { q.writePendingMessage() }
func (q Queue) runTask() { println("running a task") }
func (q Queue) acquireLock() { println("lock") }
func (q Queue) lock(n int) { if n > 0 { println("lock acquired") } }
`
	e, wt := indexedWorktree(t, map[string][]byte{"queue.go": []byte(code)})
	ctx := t.Context()
	owners, err := e.SymbolsNamed(ctx, wt, []string{"Queue"}, 2)
	if err != nil || len(owners) != 1 {
		t.Fatalf("owners: %v %v", owners, err)
	}
	for _, tc := range []struct{ query, want string }{
		{"What happens with a negative timeout when extending it?", "timeout"},
		{"How do I extend timeout?", "extendTimeout"},
		{"What happens to the pending message when running a batch?", "runBatch"},
		{"What happens to the pending message when running a task?", "writePendingMessage"},
		{"When acquiring a lock, who keeps it?", "acquireLock"},
	} {
		hit, _, err := e.TypeMember(ctx, wt, owners, tc.query, MaxEvidenceBytes)
		if err != nil || hit.Name != tc.want {
			t.Errorf("%s: got %q, %v, want %q", tc.query, hit.Name, err, tc.want)
		}
	}
}

func TestTypeMemberWrapper(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const code = `class Manifest
  # Compact the entries, removing blank names and duplicate rows.
  def compact
    copy = dup
    copy.compact!
    copy
  end
  def compact!
    @rows.reject! { |row| row.name.blank? }
    @rows.uniq!
  end
end`
	e, wt := indexedWorktree(t, map[string][]byte{"list.rb": []byte(code)})
	ctx := t.Context()
	owners, err := e.SymbolsNamed(ctx, wt, []string{"Manifest"}, 2)
	if err != nil || len(owners) != 1 {
		t.Fatalf("owners: %v %v", owners, err)
	}
	query := "How does it compact blank names and duplicate rows?"
	check := func(want string) {
		t.Helper()
		hit, _, err := e.TypeMember(ctx, wt, owners, query, MaxEvidenceBytes)
		if err != nil || hit.Name != want {
			t.Errorf("got %q, %v, want %q", hit.Name, err, want)
		}
	}
	check("compact!")
	if _, err := e.st.DB.Exec("DELETE FROM edge_candidates"); err != nil {
		t.Fatal(err)
	}
	check("compact")
}

func TestTypeMemberAbstainsWhenUnsafeOrIncomplete(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	var many strings.Builder
	for i := range 100 {
		fmt.Fprintf(&many, "int Operation%d() { return %d; }\n", i, i)
	}
	for _, tc := range []struct{ name, extra, body string }{
		{"incomplete", many.String(), "return \"ok\";"},
		{"overload", "string ReadTicket(int i) { return \"other\"; }", "return \"ok\";"},
		{"sensitive", "", "return \"ghp_" + strings.Repeat("x", 36) + "\";"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := "class Counter {\n string ReadTicket() { " + tc.body + " }\n" + tc.extra + "\n}"
			e, wt := indexedWorktree(t, map[string][]byte{"Counter.cs": []byte(code)})
			ctx := t.Context()
			owners, err := e.SymbolsNamed(ctx, wt, []string{"Counter"}, 2)
			if err != nil || len(owners) != 1 {
				t.Fatalf("owners: %v %v", owners, err)
			}
			hit, def, err := e.TypeMember(ctx, wt, owners, "read ticket", MaxEvidenceBytes)
			if err != nil || hit.Ref() != "" || def.Text != "" {
				t.Fatalf("unexpected member %v %v", hit.NodeID, err)
			}
		})
	}
}

func TestTypeMemberInherentImplAndRefresh(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e, wt := indexedWorktree(t, map[string][]byte{
		"src/lib.rs": []byte(`
struct Queue<T>(T);
impl<T> Queue<T> { fn drain_jobs(&self) -> u32 { 3 } }
impl<T> Queue<T> { fn open_port() -> u32 { 7 } }
impl<T> Worker for Queue<T> { fn read_payload(&self) -> u32 { 13 } }
impl<T> other::Queue<T> { fn rename_topic(&self) -> u32 { 19 } }
mod inner {
    pub struct Queue;
    impl Queue { fn remove_prefix() -> u32 { 23 } }
}
`),
	})
	ctx := t.Context()
	matches, err := e.TaskSubjects(ctx, wt, TaskHints{Names: []string{"Queue"}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var owners []SearchResult
	for _, m := range matches {
		if m.QualifiedName == "Queue" && m.Kind == "struct" {
			owners = append(owners, m)
		}
	}
	if len(owners) != 1 {
		t.Fatalf("owners %v", matches)
	}
	check := func(query, want string) {
		t.Helper()
		hit, body, err := e.TypeMember(ctx, wt, owners, query, MaxEvidenceBytes)
		if err != nil || hit.QualifiedName != want || (want != "") != (body.Text != "") {
			t.Fatalf("%q: got %q %q, %v, want %q", query, hit.QualifiedName, body.Text, err, want)
		}
	}
	check("drain jobs", "Queue.drain_jobs")
	check("open port", "Queue.open_port")
	check("read payload", "")
	check("rename topic", "")
	check("remove prefix", "")
	if _, err := e.st.DB.Exec(`UPDATE nodes SET dispatch='' WHERE kind='impl';
 UPDATE files SET reparse=5;
 CREATE TRIGGER keep_symbols BEFORE UPDATE ON nodes WHEN old.kind<>'impl'
  BEGIN SELECT RAISE(ABORT,'rewrote symbol'); END;
 CREATE TRIGGER keep_edges BEFORE DELETE ON edges BEGIN SELECT RAISE(ABORT,'removed edge'); END;
 CREATE TRIGGER keep_source BEFORE UPDATE OF source_rowid ON files BEGIN SELECT RAISE(ABORT,'rewrote source'); END;
 CREATE TRIGGER no_journal BEFORE INSERT ON graph_deltas BEGIN SELECT RAISE(ABORT,'recorded edit'); END;`); err != nil {
		t.Fatal(err)
	}
	check("drain jobs", "")
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check("drain jobs", "Queue.drain_jobs")
	check("read payload", "")
	var pending int
	if err := e.st.DB.QueryRow(`SELECT sum(reparse) FROM files`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending: %d %v", pending, err)
	}
}

func TestTypeMemberRejectsAmbiguousImplOwner(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e, wt := indexedWorktree(t, map[string][]byte{"lib.rs": []byte(`
#[cfg(unix)] struct Socket(u32);
#[cfg(windows)] struct Socket(u64);
impl Socket {
    fn open_channel(&self) -> bool { true }
}
`)})
	ctx := t.Context()
	owners, err := e.TaskSubjects(ctx, wt, TaskHints{Names: []string{"Socket"}}, 5)
	if err != nil || len(owners) != 2 {
		t.Fatalf("owners %v, %v", owners, err)
	}
	for _, o := range owners {
		hit, body, err := e.TypeMember(ctx, wt, []SearchResult{o}, "open channel", MaxEvidenceBytes)
		if err != nil || hit.Ref() != "" || body.Text != "" {
			t.Errorf("claimed ambiguous ownership: %+v %q %v", hit, body.Text, err)
		}
	}
}
