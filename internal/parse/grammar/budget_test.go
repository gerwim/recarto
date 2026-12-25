package grammar

import (
	"strings"
	"testing"
	"time"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func TestResumeMicros(t *testing.T) {
	for _, tc := range []struct {
		reason        string
		before, after uint64
		elapsed       time.Duration
		want          uint64
	}{
		{"descheduled", 10, 200010, time.Second, 800000},
		{"one CPU busy", 10, 1000010, time.Second, 0},
		{"half busy", 10, 500010, time.Second, 0},
		{"expired early", 10, 200010, time.Second - time.Microsecond, 0},
		{"no clock", 0, 200010, time.Second, 0},
		{"clock failed", 10, 0, time.Second, 0},
		{"clock stopped", 10, 10, time.Second, 0},
		{"after several timeouts", 10, 900010, 4 * time.Second, 100000},
		{"CPU exhausted", 10, 1000010, 4 * time.Second, 0},
		{"absolute limit", 10, 200010, 30 * time.Second, 0},
		{"near absolute limit", 10, 200010, 30*time.Second - 25*time.Millisecond, 25000},
	} {
		if got := resumeMicros(1000000, tc.before, tc.after, tc.elapsed); got != tc.want {
			t.Errorf("%s: got %d extra µs, want %d", tc.reason, got, tc.want)
		}
	}
}

// The Go binding releases its input chunks on return from each call.
// Check that the same parser can continue with fresh chunks after a
// native timeout, retaining all declarations across the boundary.
func TestContinueNativeParse(t *testing.T) {
	const count = 4096
	src := []byte("package scratch\n" + strings.Repeat("var value = 42\n", count))
	p := sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(Lookup("go")); err != nil {
		t.Fatal(err)
	}
	input := sourceInput{src: src, furthest: -1}
	p.SetTimeoutMicros(1) //nolint:staticcheck // Force a native timeout before resuming.
	if tree := p.ParseWithOptions(input.read, nil, nil); tree != nil {
		tree.Close()
		t.Fatal("expected a native timeout")
	}
	tree := parseInput(p, &input, 5_000_000)
	if tree == nil {
		t.Fatal("failed to resume")
	}
	defer tree.Close()
	root := tree.RootNode()
	if input.stalled || root.HasError() || root.EndByte() != uint(len(src)) || root.NamedChildCount() != count+1 {
		t.Fatalf("incomplete tree after resume: %d declarations, end %d", root.NamedChildCount(), root.EndByte())
	}
}
