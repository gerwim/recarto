package graph

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"math"
	"runtime"
	"sync"
	"syscall"
)

// The input is in path order. Keep that order within each group so a
// page always visits handwritten sources before generated ones.
func orderedTextFiles(paths []string) []string {
	hand := paths[:0]
	var generated []string
	for _, path := range paths {
		switch {
		case hasBinaryExt(path):
			continue
		case isGeneratedPath(path):
			generated = append(generated, path)
		default:
			hand = append(hand, path)
		}
	}
	return append(hand, generated...)
}

type contentHit struct {
	ContentMatch
	offset int
	hash   string
}

type fileScan struct {
	hits       []contentHit
	total      int
	unreadable bool
}

// Workers visit disjoint stripes in increasing path order. Once a worker
// has seen enough hits to fill the whole requested page by itself, none
// of its later hits can reach the page. It still counts every matching
// line. No worker opens a connection to the symbol database.
func scanContent(ctx context.Context, root worktreeFiles, paths []string, matcher lineMatcher, opts ContentSearchOpts) []fileScan {
	results := make([]fileScan, len(paths))
	workers := min(len(paths), runtime.GOMAXPROCS(0), 16)
	var group sync.WaitGroup
	for stripe := range workers {
		group.Go(func() {
			var buf bytes.Buffer
			remaining := opts.Offset + min(opts.Limit, math.MaxInt-opts.Offset)
			for i := stripe; i < len(paths) && ctx.Err() == nil; i += workers {
				scan, err := scanFile(ctx, root, matcher, paths[i], min(opts.MaxPerFile, remaining), opts.NoSymbols, &buf)
				if err != nil {
					results[i].unreadable = !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrInvalid) &&
						!errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, syscall.ELOOP)
					continue
				}
				results[i] = scan
				remaining -= len(scan.hits)
			}
		})
	}
	group.Wait()
	return results
}

// Regex anchors apply to the text of one logical line. Keep byte offsets
// in the original file, including both bytes of CRLF terminators.
// Small files stay in a reusable worker buffer. Large files share the
// same checked descriptor while scanning and fetching excerpts.
const streamThreshold = 512 << 10

func scanFile(ctx context.Context, root worktreeFiles, matcher lineMatcher, path string, keep int, noSymbols bool, buf *bytes.Buffer) (fileScan, error) {
	f, size, err := openRegular(root, path)
	if err != nil {
		return fileScan{}, err
	}
	defer func() { _ = f.Close() }()
	if size > streamThreshold {
		return scanStream(ctx, f, size, matcher, path, keep, noSymbols)
	}
	content, err := readSourceBytes(f, size, buf)
	if err != nil || looksBinary(content) || !matcher.possible(content) {
		return fileScan{}, err
	}
	return scanLines(ctx, matcher, path, content, keep, noSymbols), nil
}

func scanLines(ctx context.Context, matcher lineMatcher, path string, content []byte, keep int, noSymbols bool) fileScan {
	var scan fileScan
	var hash string
	var ignore map[int]int
	if exclude := matcher.exclude[path]; exclude != nil {
		// Indexed locations only describe the exact bytes that were parsed.
		hash = sha256hex(content)
		if exclude.hash == hash {
			ignore = exclude.lines
		}
	}
	for lineNo, off := 1, 0; off < len(content); lineNo++ {
		if lineNo%256 == 0 && ctx.Err() != nil {
			break
		}
		line, rest, terminated := bytes.Cut(content[off:], []byte{'\n'})
		if terminated {
			line = bytes.TrimSuffix(line, []byte{'\r'})
		}
		show := scan.total < keep
		start, end, ok := matcher.find(line, show, ignore[lineNo])
		if ok {
			scan.total++
			if show {
				if !noSymbols && hash == "" {
					hash = sha256hex(content)
				}
				scan.hits = append(scan.hits, contentHit{
					ContentMatch: ContentMatch{Path: path, Line: lineNo, Text: lineExcerpt(line, start, end)},
					offset:       off + start, hash: hash,
				})
			}
		}
		off = len(content) - len(rest)
	}
	return scan
}

func contentPage(scans []fileScan, opts ContentSearchOpts) ([]contentHit, ContentMeta) {
	var page []contentHit
	var meta ContentMeta
	skip := opts.Offset
	for _, scan := range scans {
		if scan.unreadable {
			meta.Unreadable++
			continue
		}
		meta.Total += scan.total
		meta.Available += min(scan.total, opts.MaxPerFile)
		meta.PerFileCapped = meta.PerFileCapped || scan.total > opts.MaxPerFile
		if len(page) == opts.Limit {
			continue
		}
		if skip >= len(scan.hits) {
			skip -= len(scan.hits)
			continue
		}
		hits := scan.hits[skip:]
		skip = 0
		page = append(page, hits[:min(len(hits), opts.Limit-len(page))]...)
	}
	meta.Shown = len(page)
	meta.Truncated = meta.Total-opts.Offset > meta.Shown
	return page, meta
}
