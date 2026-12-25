package mcp

import (
	"encoding/json"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/ledger"
)

// measureBudget estimates the entire compact JSON result seen by the model,
// including escaping, metadata and the budget_used field itself. The field
// stabilizes as soon as the number of digits stops changing.
func measureBudget(result any, used *int) int {
	for {
		data, err := json.Marshal(result)
		if err != nil {
			return math.MaxInt
		}
		n := ledger.EstimateTokensCeil(string(data))
		if *used == n {
			return n
		}
		*used = n
	}
}

func tokenBudget(requested, fallback int) (int, error) {
	if requested == 0 {
		return fallback, nil
	}
	if requested < 32 {
		return 0, fmt.Errorf("token_budget must be at least 32 to hold result metadata")
	}
	return requested, nil
}

// bytePrefix never splits a multi-byte rune. Byte bounds match the ledger's
// estimator and work even on an unbroken line of source code.
func bytePrefix(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// fitText finds a UTF-8 prefix that fits after JSON escaping. The caller
// supplies the response around it, including any truncation marker.
func fitText(s string, maxBytes int, fits func(string) bool) string {
	lo, hi := 0, min(len(s), maxBytes)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if fits(bytePrefix(s, mid)) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return bytePrefix(s, lo)
}

// appendWithin admits complete items only, accounting for the result envelope
// and earlier sections. The caller measures once more after its last attempt.
func appendWithin[T any](items *[]T, item T, result any, used *int, budget int) bool {
	*items = append(*items, item)
	if measureBudget(result, used) <= budget {
		return true
	}
	*items = (*items)[:len(*items)-1]
	return false
}

// PageInfo reports the cost of a requested budget or a shortened result.
// Ordinary small responses keep their original wire shape.
type PageInfo struct {
	Truncated  bool `json:"truncated,omitempty"`
	BudgetUsed int  `json:"budget_used,omitempty"`
}

const defaultPageBudget = 1500

// A complete row always consumes at least one token. Bound work before
// exact budgeting and leave room to probe one extra row for truncation.
func rowLimit(requested, fallback, budget int) int {
	if budget <= 0 {
		budget = defaultPageBudget
	}
	return min(effectiveLimit(requested, fallback), budget, math.MaxInt-1)
}

// fitRows applies a single budget after routing and merging repositories.
// Always return a prefix of whole rows so paging by offset + count cannot
// silently skip matches. Never cut a call chain in the middle.
func fitRows[T any](result any, page *PageInfo, rows *[]T, count *int, requested int) error {
	all := *rows
	return page.fit(result, requested, len(all), func(n int) {
		*rows = all[:n]
		if count != nil {
			*count = n
		}
	})
}

// fit takes the largest prefix that fits. resize must always rebuild from
// the original slices, since binary search can move in either direction.
func (page *PageInfo) fit(result any, requested, size int, resize func(int)) error {
	budget, err := tokenBudget(requested, defaultPageBudget)
	if err != nil {
		return err
	}
	if measureBudget(result, &page.BudgetUsed) <= budget {
		if requested == 0 {
			page.BudgetUsed = 0
		}
		return nil
	}
	page.Truncated = true
	fits := func(n int) bool {
		resize(n)
		return measureBudget(result, &page.BudgetUsed) <= budget
	}
	lo, hi := 0, size
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if fits(mid) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if !fits(lo) || lo == 0 && size > 0 {
		return fmt.Errorf("raise token_budget to fit the result metadata and one complete item")
	}
	return nil
}
