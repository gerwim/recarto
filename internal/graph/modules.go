package graph

import (
	"context"
	"database/sql"
	"path"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// Module keys in different families cannot refer to one another.
// TypeScript and JavaScript share a family, including emitted paths.
type moduleFamilies uint8

const (
	scriptModules moduleFamilies = 1 << iota
	pythonModules
	goPackages
)

func moduleFamily(language string) moduleFamilies {
	switch language {
	case "go":
		return goPackages
	case "python":
		return pythonModules
	default:
		return scriptModules
	}
}

// Script paths determine their possible module specifiers.
// Keep all plausible spellings. Resolution requires exactly one matching
// script in the worktree, including scripts with no recorded exports.
func moduleSpecifiers(file string) []string {
	ext := path.Ext(file)
	stem := strings.TrimSuffix(file, ext)
	if stem == "" || strings.HasSuffix(stem, "/") {
		return nil
	}
	switch ext {
	case ".py", ".pyw":
		return pythonModuleKeys(stem)
	case ".mts", ".cts":
		if strings.HasSuffix(stem, ".d") {
			return nil
		}
		return []string{file, strings.TrimSuffix(file, "ts") + "js"}
	case ".mjs", ".cjs":
		return []string{file}
	case ".ts":
		if strings.HasSuffix(stem, ".d") {
			return nil
		}
	case ".tsx", ".js", ".jsx":
	default:
		return nil
	}
	keys := []string{file, stem}
	// TypeScript source commonly names the emitted JavaScript in imports.
	if ext != ".js" {
		keys = append(keys, stem+".js")
	}
	if ext == ".tsx" || ext == ".ts" {
		keys = append(keys, stem+".jsx")
	}
	if path.Base(stem) == "index" {
		keys = append(keys, path.Dir(stem))
	}
	return keys
}

// Python module keys start with a slash to keep dotted imports separate
// from relative script paths. Resolve against the checkout and conventional
// src layout. An arbitrary path suffix cannot establish a package root.
func pythonModuleKey(module string) string {
	if module == "" {
		return "/python"
	}
	return "/python." + module
}

func pythonModuleKeys(stem string) []string {
	if strings.Contains(stem, ".") {
		return nil
	}
	if path.Base(stem) == "__init__" {
		stem = path.Dir(stem)
		if stem == "." {
			stem = ""
		}
	}
	keys := []string{pythonModuleKey(strings.ReplaceAll(stem, "/", "."))}
	if pkg, ok := strings.CutPrefix(stem, "src/"); ok && pkg != "" {
		keys = append(keys, pythonModuleKey(strings.ReplaceAll(pkg, "/", ".")))
	}
	return keys
}

func moduleRequest(file, request string) string {
	if !strings.HasPrefix(request, "./") && !strings.HasPrefix(request, "../") {
		return ""
	}
	// A directory-only request cannot resolve to a file with the same stem.
	if strings.HasSuffix(request, "/") || path.Base(request) == "." || path.Base(request) == ".." {
		request = path.Join(request, "index")
	}
	key := path.Join(path.Dir(file), request)
	if key == ".." || strings.HasPrefix(key, "../") || path.IsAbs(key) {
		return ""
	}
	return key
}

// Within a Go directory the lookup key is package.name, including
// unexported declarations. Neither identifier can contain a dot or
// slash. A leading slash separates these keys from script paths.
func goPackagePrefix(file, pkg string) string { return "/go/" + path.Dir(file) + "/" + pkg + "." }

type moduleRows struct {
	paths   []string
	members []string
	exports []parse.FunctionExport
	calls   []parse.ImportedCall
}

func indexModule(file string, res parse.Result) moduleRows {
	if res.Language == "go" {
		if res.Package == "" {
			return moduleRows{}
		}
		m := moduleRows{exports: res.Exports}
		prefix := goPackagePrefix(file, res.Package)
		// Store the package prefix once for declarations without a
		// callable body. Generated files may have thousands of constants.
		functions := make(map[string]bool, len(res.Exports))
		for _, ex := range res.Exports {
			functions[ex.Name] = true
			m.paths = append(m.paths, prefix+ex.Name)
		}
		for _, name := range res.PackageNames {
			if !functions[name] {
				m.members = append(m.members, name)
			}
		}
		if len(m.members) > 0 {
			m.paths = append(m.paths, prefix)
		}
		for _, call := range res.Imported {
			call.Module = prefix + call.Name
			m.calls = append(m.calls, call)
		}
		return m
	}
	keys := moduleSpecifiers(file)
	if len(keys) == 0 {
		return moduleRows{}
	}
	m := moduleRows{paths: keys, exports: res.Exports, members: res.PackageNames}
	for _, call := range res.Imported {
		if res.Language == "python" {
			call.Module = pythonModuleKey(call.Module)
		} else {
			call.Module = moduleRequest(file, call.Module)
		}
		if call.Module != "" {
			m.calls = append(m.calls, call)
		}
	}
	return m
}

// Use the final node IDs after matching surviving declarations. New edges
// come from the writer's reserved range, backfilled ones from the old file.
func (s *writeStmts) writeModule(ctx context.Context, fileID string, g fileGraph, edgeID func(int) string) error {
	for _, key := range g.module.paths {
		if _, err := s.modulePath.ExecContext(ctx, fileID, key); err != nil {
			return err
		}
	}
	for _, member := range g.module.members {
		if _, err := s.packageName.ExecContext(ctx, fileID, member); err != nil {
			return err
		}
	}
	for _, export := range g.module.exports {
		if _, err := s.moduleExport.ExecContext(ctx, fileID, export.Name, g.nodes[export.Symbol].id, export.Uncertain); err != nil {
			return err
		}
	}
	for _, call := range g.module.calls {
		id := edgeID(call.Edge)
		if id == "" {
			return errChangedDeclarations
		}
		var pkg string
		if call.ThroughPackage {
			if end := strings.LastIndexByte(call.Module, '.'); end > 0 {
				pkg = call.Module[:end]
			} else {
				continue
			}
		}
		if _, err := s.moduleCall.ExecContext(ctx, id, call.Module, call.Name, pkg); err != nil {
			return err
		}
	}
	return nil
}

// Module extraction adds no calls. Map new bindings to the previous
// edges by the original byte offsets and local names. If a call is
// missing or ambiguous the batch retries with a regular file reindex.
func (s *writeStmts) refreshModule(ctx context.Context, c store.Conn, fileID string, g fileGraph) error {
	type site struct {
		start      int64
		name, recv string
	}
	var ids map[site]string
	if len(g.module.calls) > 0 {
		ids = make(map[site]string, len(g.module.calls))
		err := scan(ctx, c, `SELECT id,start_byte,dst_name,dst_recv FROM edges
    WHERE file_id=? AND kind='calls' AND syntax=''`, func(rows *sql.Rows) error {
			var key site
			var id string
			if err := rows.Scan(&id, &key.start, &key.name, &key.recv); err != nil {
				return err
			}
			if _, exists := ids[key]; exists {
				id = ""
			}
			ids[key] = id
			return nil
		}, fileID)
		if err != nil {
			return err
		}
	}
	return s.writeModule(ctx, fileID, g, func(i int) string {
		e := &g.edges[i]
		return ids[site{e.startByte, e.dstName, e.recv}]
	})
}
