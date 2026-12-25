package graph

import (
	"bytes"
	"context"
	"database/sql"
	"io/fs"
	"path"
	"slices"
	"sync"

	"golang.org/x/mod/modfile"

	"github.com/gerwim/recarto/internal/gomethods"
	"github.com/gerwim/recarto/internal/store"
)

// Go has no implements clauses. Pay for a declaration check only on a Go
// hierarchy query. The index is private to one engine, bounded to one
// worktree, and keyed by the exact file list in the caller's read snapshot.
// A second process can reindex without notifying this engine.
type goMethodCache struct {
	mu       sync.Mutex
	worktree string
	files    []goSource
	index    *gomethods.Index
}

type goSource struct {
	name, hash, pkg string
	size            int64
}

func (c *goMethodCache) candidates(ctx context.Context, db store.Conn, wt string, root gomethods.Root, up bool, files []string) ([]gomethods.Match, error) {
	var found bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM nodes n JOIN files f ON f.id=n.file_id
 WHERE n.name=? AND n.name=n.qualified_name AND n.kind='type'
   AND f.worktree=? AND f.language='go' AND f.path NOT GLOB '*_test.go')`, root.Name, wt).Scan(&found)
	if err != nil || !found {
		return nil, err
	}
	checkout, err := openWorktree(wt)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = checkout.Close() }()
	sources, err := goSources(ctx, db, wt, checkout)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.index == nil || wt != c.worktree || !slices.Equal(sources, c.files) {
		idx, err := checkGoSources(ctx, checkout, sources)
		if err != nil || idx == nil {
			return nil, err
		}
		c.worktree, c.index, c.files = wt, idx, sources
	}
	if len(files) == 0 {
		return c.index.Lookup(root, up), nil
	}
	if !up {
		return slices.DeleteFunc(c.index.Lookup(root, false), func(m gomethods.Match) bool {
			return !slices.Contains(files, m.Path)
		}), nil
	}
	// For an upward traversal, the named file owns the concrete type.
	var out []gomethods.Match
	for _, file := range files {
		root.Path = file
		out = append(out, c.index.Lookup(root, true)...)
	}
	return out, nil
}

// Match native buildable package declarations. Test files can temporarily
// add methods to production types, so keep them out of the production set.
func goSources(ctx context.Context, db store.Conn, wt string, checkout worktreeFiles) ([]goSource, error) {
	var files []goSource
	packages := make(map[string]string)
	err := store.ReadRows(ctx, db, `SELECT path,content_hash,size FROM files
 WHERE worktree=? AND language='go' AND path NOT GLOB '*_test.go' ORDER BY path`, func(rows *sql.Rows) error {
		for rows.Next() {
			var f goSource
			if err := rows.Scan(&f.name, &f.hash, &f.size); err != nil {
				return err
			}
			if !fs.ValidPath(f.name) {
				continue
			}
			f.pkg = goPackage(checkout, packages, path.Dir(f.name))
			files = append(files, f)
		}
		return nil
	}, wt)
	return files, err
}

// Resolve a nested module before its parent. Only the module directive
// determines local package names. Replacements, the module cache and
// environment-based dependency discovery are deliberately out of scope.
func goPackage(checkout worktreeFiles, packages map[string]string, dir string) string {
	if name, ok := packages[dir]; ok {
		return name
	}
	var name string
	if file, size, err := openRegular(checkout, path.Join(dir, "go.mod")); err == nil {
		if size <= 1<<20 {
			if data, err := readSourceBytes(file, size, &bytes.Buffer{}); err == nil {
				name = modfile.ModulePath(data)
			}
		}
		_ = file.Close()
	}
	if name == "" {
		name = "."
		if dir != "." {
			name = path.Join(goPackage(checkout, packages, path.Dir(dir)), path.Base(dir))
		}
	}
	packages[dir] = name
	return name
}

func checkGoSources(ctx context.Context, checkout worktreeFiles, files []goSource) (*gomethods.Index, error) {
	var b gomethods.Builder
	var buf bytes.Buffer
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, size, err := openRegular(checkout, f.name)
		if err != nil {
			return nil, nil
		}
		if size != f.size {
			_ = file.Close()
			return nil, nil
		}
		data, err := readSourceBytes(file, size, &buf)
		_ = file.Close()
		// Never mix versions, or cache a partial snapshot if an edit races
		// the first lookup. The next fresh index will supply the new hashes.
		if err != nil || sha256hex(data) != f.hash {
			return nil, nil
		}
		b.Add(f.pkg, f.name, data)
	}
	return b.Build(ctx)
}
