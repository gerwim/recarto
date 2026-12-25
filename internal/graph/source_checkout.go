package graph

import (
	"context"
	"slices"
)

// A concept search may rank the same definitions from a content posting
// list and from call edges. Check Git membership once for the union of the
// candidate files. Never hold a SQLite transaction while consulting Git or
// opening source files. A separate content hash still guards each read.
type sourceCheckout struct {
	worktree string
	paths    []string
	listed   map[string]bool
	checked  bool
}

func (s *sourceCheckout) include(path string) {
	if !slices.Contains(s.paths, path) {
		s.paths = append(s.paths, path)
	}
}

// Each stage has its own bounded reader. Nothing retains source bytes
// between stages. The slice passed to visit is valid only for that call.
func (s *sourceCheckout) scan(ctx context.Context, files []sourceCandidate, visit func(sourceCandidate, []byte)) error {
	if len(files) == 0 {
		return ctx.Err()
	}
	if !s.checked {
		for _, file := range files {
			s.include(file.path)
		}
		listed, err := liveGitPaths(ctx, s.worktree, s.paths...)
		if err != nil {
			return ctx.Err()
		}
		s.listed, s.checked = listed, true
	}
	root, err := openWorktree(s.worktree)
	if err != nil {
		return ctx.Err()
	}
	defer root.Close()
	reader := evidenceReader{root: root, remaining: MaxEvidenceBytes}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.listed != nil && !s.listed[file.path] {
			continue
		}
		if src, ok := reader.read(file.path, file.hash); ok {
			visit(file, src)
		}
	}
	return ctx.Err()
}
