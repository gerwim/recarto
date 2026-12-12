// Package feedback opens Recarto's global, cross-repo "feedback about Recarto
// itself" store. It is keyed by a reserved repo-id and is independent of the
// current git repo or working directory, so reports written from any repo collect
// in one queue and `recarto feedback` reads them from anywhere.
package feedback

import (
	"errors"
	"os"
	"sort"
	"strings"

	"github.com/gerwim/recarto/internal/cache"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
)

// StoreID is the reserved repo-id for the global feedback store. Real repo-ids are
// git-hash derived, so a leading-underscore sentinel cannot collide with one.
const StoreID = "_recarto_feedback"

// RepoRefPrefix prefixes the source-repo tag ref carried on a feedback report, so
// reinforcement unions the set of repos a report was seen in. The report handler
// writes RepoRefPrefix+<repo>; the `recarto feedback` CLI strips it for display.
const RepoRefPrefix = "repo:"

// ValidSignalType reports whether s is one of the supported report types:
// error, quality, friction, or gap.
func ValidSignalType(s string) bool {
	switch s {
	case "error", "quality", "friction", "gap":
		return true
	default:
		return false
	}
}

// SortReports ranks feedback reports by occurrences (ReinforcementCount) desc,
// then most recent (UpdatedAt) desc, then ID asc for deterministic paging.
func SortReports(recs []*memory.Record) {
	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].ReinforcementCount != recs[j].ReinforcementCount {
			return recs[i].ReinforcementCount > recs[j].ReinforcementCount
		}
		if recs[i].UpdatedAt != recs[j].UpdatedAt {
			return recs[i].UpdatedAt > recs[j].UpdatedAt
		}
		return recs[i].ID < recs[j].ID
	})
}

// SourceRepos returns sorted, deduplicated repo names from repo: tag refs.
// Always returns a non-nil slice ([]string{} when none).
func SourceRepos(r *memory.Record) []string {
	repos := []string{}
	if r == nil {
		return repos
	}
	seen := make(map[string]bool)
	for _, ref := range r.Refs {
		if ref.Type != memory.RefTag || !strings.HasPrefix(ref.Value, RepoRefPrefix) {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(ref.Value, RepoRefPrefix))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		repos = append(repos, name)
	}
	sort.Strings(repos)
	return repos
}

// ReportDetail returns Extra["detail"] when non-empty, otherwise r.Body with a
// leading "<Title>\n\n" prefix stripped when present.
func ReportDetail(r *memory.Record) string {
	if r == nil {
		return ""
	}
	if d := ExtraString(r, "detail"); d != "" {
		return d
	}
	if r.Title != "" {
		if stripped, ok := strings.CutPrefix(r.Body, r.Title+"\n\n"); ok {
			return stripped
		}
	}
	return r.Body
}

// ExtraString returns string value r.Extra[key] or "" if absent/non-string.
func ExtraString(r *memory.Record, key string) string {
	if r == nil || r.Extra == nil {
		return ""
	}
	v, _ := r.Extra[key].(string)
	return v
}

// Bundle is an open feedback store and its memory engine. Close it when done.
type Bundle struct {
	Store  *store.Store
	Engine *memory.Engine
	clk    clock.Clock
}

// Open opens — creating and migrating on first use — the global feedback store.
// It ignores the working directory and git: the path is fixed under the cache dir.
// storeOpts reach store.Open unchanged; the MCP report handler passes
// store.WithQuickCheck because it runs inside a long-lived serving process, and
// this store is opened nowhere else in that process (so it would otherwise never
// get a proactive check).
func Open(clk clock.Clock, storeOpts ...store.Option) (*Bundle, error) {
	if clk == nil {
		clk = clock.Real{}
	}
	path, err := cache.StorePath(StoreID)
	if err != nil {
		return nil, err
	}
	return openAt(path, clk, storeOpts...)
}

// OpenExisting opens the global feedback store if its file already exists on
// disk, returning (nil, nil) when it does not. Used by background/hook/CLI
// retry paths so sessions that never filed a report avoid creating the store.
func OpenExisting(clk clock.Clock, storeOpts ...store.Option) (*Bundle, error) {
	if clk == nil {
		clk = clock.Real{}
	}
	path, err := cache.StorePath(StoreID)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return openAt(path, clk, storeOpts...)
}

func openAt(path string, clk clock.Clock, storeOpts ...store.Option) (*Bundle, error) {
	st, err := store.Open(path, storeOpts...)
	if err != nil {
		return nil, err
	}
	led := ledger.New(st)
	eng := memory.New(st, led, clk)
	return &Bundle{Store: st, Engine: eng, clk: clk}, nil
}

// Close releases the underlying store.
func (b *Bundle) Close() error { return b.Store.Close() }
