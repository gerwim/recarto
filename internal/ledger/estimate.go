package ledger

import "math"

// charsPerToken is the heuristic ratio for estimating model tokens from
// character length (~3.8 ≈ OpenWolf parity, good to ~15%).
const charsPerToken = 3.8

// EstimateTokens approximates the number of model tokens in s. It is a pure
// function so callers can budget recall output without a tokenizer dependency.
func EstimateTokens(s string) int {
	return EstimateTokensBytes(len(s))
}

// EstimateTokensBytes estimates the same cost as EstimateTokens without
// materializing concatenated strings or transferring stored text to Go.
func EstimateTokensBytes(size int) int {
	if size <= 0 {
		return 0
	}
	n := float64(size) / charsPerToken
	if n < 1 {
		return 1
	}
	return int(n + 0.5)
}

// EstimateTokensCeil is EstimateTokens rounded up: the costs of parts add up to
// at least the estimate of their concatenation, so a sum of costs that stays
// within a budget keeps the whole text within it.
func EstimateTokensCeil(s string) int {
	if s == "" {
		return 0
	}
	return int(math.Ceil(float64(len(s)) / charsPerToken))
}

// Capacity returns the largest encoded byte count whose rounded-up
// token estimate fits. Use it when comparing alternative representations
// with known JSON sizes. The final result is still measured after encoding.
func Capacity(tokens int) int {
	if tokens <= 0 {
		return 0
	}
	n := math.Floor(float64(tokens) * charsPerToken)
	if n >= float64(math.MaxInt) {
		return math.MaxInt
	}
	return int(n)
}

// ByteLimit is a conservative upper bound for text that can fit a token
// budget before JSON escaping. Final admission still uses the encoded size.
func ByteLimit(tokens int) int {
	if tokens <= 0 {
		return 0
	}
	n := math.Ceil(float64(tokens) * charsPerToken)
	if n >= float64(math.MaxInt) {
		return math.MaxInt
	}
	return int(n)
}
