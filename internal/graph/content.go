package graph

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// ContentMatch is one line in a source file matching a content search, annotated
// with the enclosing symbol from the graph so the LLM gets grep-style recall
// plus structural context in a single result.
type ContentMatch struct {
	isTest bool
	Path   string // repo-relative, slash-separated
	Line   int    // 1-based line number
	Text   string // the matching line, trimmed and length-capped
	Symbol string // qualified name of the enclosing definition, or "" at file scope
	Kind   string // kind of the enclosing definition (method, class, …)
}

// IsTest covers test files and inline tests identified by the index.
func (m ContentMatch) IsTest() bool { return m.isTest || isTestPath(m.Path) }

// ContentSearchOpts tunes a content search.
type ContentSearchOpts struct {
	Regex      bool   // treat pattern as a regular expression (default: literal substring)
	IgnoreCase bool   // case-insensitive match
	PathGlob   string // optional doublestar glob over the repo-relative path (** spans dirs)
	Language   string // optional language filter (go, csharp, …)
	Limit      int    // max matches returned (default 50)
	MaxPerFile int    // max matches per file (default 5)
	Offset     int    // skip the first N matches of the stable result order (paging)
	NoSymbols  bool   // leave matches without enclosing-symbol attribution
	CountOnly  bool   // compute totals without collecting lines or symbols
}

// ListError is a content search that could not list its worktree's files.
type ListError struct{ Err error }

func (e *ListError) Error() string { return e.Err.Error() }
func (e *ListError) Unwrap() error { return e.Err }

// CanList reports, as a *ListError, why worktree's files cannot be listed the
// way a content search without language lists them (git, else a walk).
func CanList(ctx context.Context, worktree string) error {
	_, err := listSearchableFiles(ctx, worktree)
	if err != nil {
		return &ListError{Err: err}
	}
	return nil
}

// ContentMeta describes the completeness of a content search so a caller can tell
// the LLM whether the page is exhaustive. Without it, the global/per-file caps
// truncate silently and grep-style "I've seen every hit" reasoning is wrong.
type ContentMeta struct {
	Total         int  // every matching line across all matching files, both caps ignored
	Unreadable    int  // regular files skipped because of a read failure
	Available     int  // lines reachable by paging after the per-file cap
	Shown         int  // number of matches actually returned (== len(result))
	Truncated     bool // lines remain beyond this page or were withheld by the per-file cap
	PerFileCapped bool // at least one file had more matches than MaxPerFile
}

// ReadWarning distinguishes a partial scan from an exhaustive miss.
func (m ContentMeta) ReadWarning() string {
	if m.Unreadable == 0 {
		return ""
	}
	if m.Unreadable == 1 {
		return "Incomplete search. One file could not be read."
	}
	return fmt.Sprintf("Incomplete search. %d files could not be read.", m.Unreadable)
}

// SearchContent searches the live worktree, including unindexed text.
// Hits in unchanged source files also include their enclosing symbol.
func (e *Engine) SearchContent(ctx context.Context, worktree, pattern string, opts ContentSearchOpts) ([]ContentMatch, error) {
	matches, _, err := e.SearchContentWithMeta(ctx, worktree, pattern, opts)
	return matches, err
}

// SearchContentWithMeta is SearchContent plus a ContentMeta describing whether
// the returned page is complete. It counts every matching line (ignoring both the
// global limit and the per-file cap) so the caller can report "showing N of M"
// instead of presenting a silently-truncated page as the whole answer.
func (e *Engine) SearchContentWithMeta(ctx context.Context, worktree, pattern string, opts ContentSearchOpts) ([]ContentMatch, ContentMeta, error) {
	re, err := compilePattern(pattern, opts.Regex, opts.IgnoreCase)
	if err != nil {
		return nil, ContentMeta{}, err
	}
	matcher := newLineMatcher(re)
	page, meta, err := e.searchContent(ctx, worktree, matcher, opts)
	if err == nil {
		_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
	}
	return page, meta, err
}

// searchContent is shared by plain text searches and the reference
// fallback. Only the public operation records a query in the ledger.
func (e *Engine) searchContent(ctx context.Context, worktree string, matcher lineMatcher, opts ContentSearchOpts) ([]ContentMatch, ContentMeta, error) {
	if opts.CountOnly {
		opts.Offset, opts.Limit = 0, 0
	} else if opts.Limit <= 0 {
		opts.Limit = DefaultContentLimit
	}
	if opts.MaxPerFile <= 0 {
		opts.MaxPerFile = 5
	}
	var meta ContentMeta
	paths, err := e.contentPaths(ctx, worktree, opts.Language)
	if err != nil {
		return nil, meta, err
	}
	if opts.PathGlob != "" {
		kept := paths[:0]
		for _, p := range paths {
			if globMatch(opts.PathGlob, p) {
				kept = append(kept, p)
			}
		}
		paths = kept
	}

	root, err := openWorktree(worktree)
	if err != nil {
		return nil, meta, &ListError{Err: err}
	}
	defer func() { _ = root.Close() }()
	opts.Offset = max(0, opts.Offset)
	scans := scanContent(ctx, root, orderedTextFiles(paths), matcher, opts)
	if err := ctx.Err(); err != nil {
		return nil, meta, err
	}
	page, meta := contentPage(scans, opts)
	if !opts.NoSymbols {
		if err := e.attributeContent(ctx, worktree, page); err != nil {
			return nil, meta, err
		}
	}
	out := make([]ContentMatch, len(page))
	for i := range page {
		out[i] = page[i].ContentMatch
	}
	return out, meta, nil
}

// Without a language filter, search text files of any type. A language
// filter restricts the scan to the index. Re-check live Git membership
// because an ignore rule can change before the next index refresh.
func (e *Engine) contentPaths(ctx context.Context, worktree, language string) ([]string, error) {
	if language == "" {
		paths, err := listSearchableFiles(ctx, worktree)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &ListError{Err: err}
		}
		return paths, nil
	}
	listed, err := liveGitPaths(ctx, worktree)
	if err != nil {
		return nil, err
	}
	rows, err := e.st.DB.QueryContext(ctx, `SELECT path FROM files WHERE worktree=? AND language=? ORDER BY path`, worktree, language)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		if listed == nil || listed[p] {
			paths = append(paths, p)
		}
	}
	return paths, rows.Err()
}

// liveGitPaths checks indexed candidates against Git's current ignore
// rules. A nil set means the worktree is outside Git.
func liveGitPaths(ctx context.Context, worktree string, paths ...string) (map[string]bool, error) {
	if !hasGitDir(worktree) {
		return nil, nil
	}
	listed := make(map[string]bool, len(paths))
	list := func(includeUntracked bool, names []string) error {
		found, err := gitFileList(ctx, worktree, "", includeUntracked, names)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &ListError{Err: err}
		}
		for _, p := range found {
			listed[p] = true
		}
		return nil
	}
	// With paths in unrelated directories, --others can walk the entire
	// checkout. The index alone suffices when every candidate is tracked.
	if len(paths) > 1 {
		if err := list(false, paths); err != nil {
			return nil, err
		}
		var unknown []string
		for _, p := range paths {
			if !listed[p] {
				unknown = append(unknown, p)
			}
		}
		if len(unknown) == 0 {
			return listed, nil
		}
		paths = unknown
	}
	if err := list(true, paths); err != nil {
		return nil, err
	}
	return listed, nil
}

// listSearchableFiles enumerates every file grep should scan in worktree. When
// worktree is a git repo it uses `git ls-files` (tracked + untracked-but-not-
// ignored), so .gitignore is honored exactly like ripgrep; otherwise it walks the
// filesystem under the directory denylist. Unlike the indexer's Source.List it
// does NOT filter by code-language extension — grep must reach config, build,
// docs, and data files the graph never parses.
func listSearchableFiles(ctx context.Context, worktree string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	paths, err := lsFiles(ctx, worktree, "")
	if err == nil {
		slices.Sort(paths)
		return slices.Compact(paths), nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// A failed listing inside a checkout gives us no reliable way to
	// distinguish ignored files. Apply the same rule as the indexer.
	if inGitRepo(ctx, worktree, "") {
		return nil, err
	}
	// Not a git repo (or git missing): walk the filesystem, skipping the denylist.
	werr := filepath.WalkDir(worktree, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if skipDir[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(worktree, p)
		if rerr != nil {
			return rerr
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if werr != nil {
		return nil, werr
	}
	slices.Sort(paths)
	return paths, nil
}

// binaryExt lists extensions whose contents are never grep-able text, so the file
// is skipped before it is even read. (SVG is XML and deliberately absent.)
var binaryExt = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".ico": true, ".bmp": true, ".tiff": true, ".pdf": true, ".zip": true,
	".gz": true, ".tar": true, ".tgz": true, ".7z": true, ".rar": true,
	".dll": true, ".exe": true, ".so": true, ".dylib": true, ".bin": true,
	".class": true, ".o": true, ".a": true, ".lib": true, ".pdb": true,
	".woff": true, ".woff2": true, ".ttf": true, ".eot": true, ".otf": true,
	".mp4": true, ".mov": true, ".mp3": true, ".wav": true, ".avi": true,
	".snk": true, ".pfx": true, ".nupkg": true, ".wasm": true,
}

func hasBinaryExt(p string) bool {
	return binaryExt[strings.ToLower(filepath.Ext(p))]
}

const binaryProbe = 8000

// looksBinary reports whether content is binary, detected by a NUL byte in the
// head — the same heuristic grep and ripgrep use to skip non-text files.
func looksBinary(content []byte) bool {
	return bytes.IndexByte(content[:min(len(content), binaryProbe)], 0) >= 0
}

// globMatch reports whether the repo-relative, slash-separated path p matches
// glob. It uses doublestar semantics: a single * stays within one path segment
// while ** spans separators, so recursive patterns (**/*.cs, src/**, src/**/*.cs)
// work — unlike stdlib path.Match, which has no ** and silently filtered every
// nested file to zero. A glob with no slash is matched against the basename so
// the common *.cs / *Handler*.cs forms still match files at any depth.
func globMatch(glob, p string) bool {
	if !strings.Contains(glob, "/") {
		if ok, _ := doublestar.Match(glob, path.Base(p)); ok {
			return true
		}
	}
	ok, _ := doublestar.Match(glob, p)
	return ok
}
