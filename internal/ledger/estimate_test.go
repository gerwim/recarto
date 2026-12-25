package ledger

import (
	"math"
	"strings"
	"testing"
)

func TestEstimateTokens(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"a", 1},           // < 1 token rounds up to 1
		{"hello world", 3}, // 11 chars / 3.8 ≈ 2.9 → 3
		{"abcdefghij", 3},  // 10 / 3.8 ≈ 2.6 → 3
	}
	for _, c := range cases {
		if got := EstimateTokens(c.in); got != c.want {
			t.Errorf("EstimateTokens(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestEstimateTokensCeilBoundsTheWhole(t *testing.T) {
	whole := "- [learning, recarto] a title\n  a body of some length\n  caveat\n"
	for _, cut := range [][]int{{1}, {7, 20}, {3, 9, 30, 41}} {
		sum, from := 0, 0
		for _, c := range append(cut, len(whole)) {
			sum += EstimateTokensCeil(whole[from:c])
			from = c
		}
		if sum < EstimateTokens(whole) {
			t.Errorf("cut at %v: parts cost %d, whole %d", cut, sum, EstimateTokens(whole))
		}
	}
}

func TestByteLimitBoundsUnescapedText(t *testing.T) {
	if ByteLimit(-1) != 0 || ByteLimit(0) != 0 || ByteLimit(math.MaxInt) != math.MaxInt {
		t.Fatal("byte limit did not saturate")
	}
	text := strings.Repeat("x", 100_000)
	for n := range len(text) + 1 {
		cost := EstimateTokensCeil(text[:n])
		if limit := ByteLimit(cost); limit < n || limit > n+4 {
			t.Fatalf("%d bytes, cost %d, bound %d", n, cost, limit)
		}
	}
}

func TestCapacityMatchesRoundedBudget(t *testing.T) {
	for n := 0; n <= 1200; n++ {
		size := Capacity(n)
		if EstimateTokensCeil(strings.Repeat("x", size)) > n || EstimateTokensCeil(strings.Repeat("x", size+1)) <= n {
			t.Fatalf("capacity at %d: %d bytes", n, size)
		}
	}
	if Capacity(math.MaxInt) != math.MaxInt || Capacity(-1) != 0 {
		t.Error("capacity overflow")
	}
}
