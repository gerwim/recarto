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
