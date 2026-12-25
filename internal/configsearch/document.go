// Package configsearch finds small, verifiable declarations in build
// files and settings. It never evaluates scripts or expands variables.
package configsearch

import (
	"bytes"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/secretfilter"
)

type format uint8

const (
	unknown format = iota
	container
	goMod
	requirements
	jsonFile
	yamlFile
	tomlFile
	xmlProject
	properties
)

// Keep discovery and extraction on the same allowlist. A path supplied
// by the caller is still subject to these checks.
func formatOf(file string) format {
	name := strings.ToLower(path.Base(file))
	switch name {
	case "go.mod":
		return goMod
	case "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml":
		return unknown
	}
	switch {
	case containerName(name):
		return container
	case strings.HasSuffix(name, ".txt") && strings.HasPrefix(name, "requirements"):
		return requirements
	case strings.HasSuffix(name, ".env.example"), strings.HasSuffix(name, ".env.sample"),
		strings.HasSuffix(name, ".env.template"):
		return properties
	case strings.HasPrefix(name, ".env."):
		return unknown
	}
	switch path.Ext(name) {
	case ".yaml", ".yml":
		return yamlFile
	case ".json":
		return jsonFile
	case ".toml":
		return tomlFile
	case ".csproj", ".fsproj", ".vbproj", ".props", ".targets":
		return xmlProject
	case ".ini", ".properties", ".cfg":
		return properties
	}
	return unknown
}

func containerName(name string) bool {
	for _, base := range []string{"dockerfile", "containerfile"} {
		if name == base || strings.HasPrefix(name, base+".") || strings.HasSuffix(name, "."+base) {
			return true
		}
	}
	return false
}

type role uint8

const (
	setting role = iota
	version
	dependency
	image
)

// A declaration always points into the supplied bytes. Scope is a parent
// key such as services.web, never an inferred link to a code symbol.
type declaration struct {
	key, scope string
	subject    string
	line       int
	text       string
	role       role
}

type document struct {
	data   []byte
	starts []int
	rows   []declaration
}

func parse(file string, src []byte) ([]declaration, bool) {
	if !utf8.Valid(src) || bytes.IndexByte(src, 0) >= 0 {
		return nil, false
	}
	d := document{data: src, starts: []int{0}}
	for i, b := range src {
		if b == '\n' {
			d.starts = append(d.starts, i+1)
		}
	}
	var ok bool
	switch f := formatOf(file); f {
	case jsonFile:
		ok = d.json()
	case yamlFile:
		ok = d.yaml()
	case tomlFile:
		ok = d.toml()
	case xmlProject:
		ok = d.project()
	case goMod:
		ok = d.module()
	case requirements, container, properties:
		ok = d.assignments(f)
	}
	if !ok {
		return nil, false
	}
	return d.rows, true
}

func (d *document) line(n int) string {
	if n < 1 || n > len(d.starts) {
		return ""
	}
	end := len(d.data)
	if n < len(d.starts) {
		end = d.starts[n] - 1
	}
	return strings.TrimSpace(string(d.data[d.starts[n-1]:end]))
}

// JSON and TOML may contain several assignments on a single line.
// Preserve only the exact byte range of the requested declaration.
func (d *document) span(start, end int, scope, key, value string, kind role) {
	if start < 0 || start >= end || end > len(d.data) || end-start > maxText {
		return
	}
	start = end - len(bytes.TrimLeft(d.data[start:end], " \r\n\t"))
	n, _ := slices.BinarySearch(d.starts, start+1)
	text := strings.TrimSpace(string(d.data[start:end]))
	d.add(n, text, scope, key, value, kind)
}

const (
	maxText  = 320
	maxKey   = 128
	maxDepth = 32
)

// This is an automatic evidence path, so use a narrower contract than
// grep. Skip credentials, large data, templates and non-scalar values.
// Never return a redacted or reconstructed value as a declaration.
var (
	sensitive  = regexp.MustCompile(`(?i)password|passwd|secret|credential|private.?key|api.?key|access.?key|auth.?key|token|connection.?string|(?:^|[./_-])(?:auth|pwd|cert|key|secrets?)(?:$|[./_-])`)
	plainKey   = regexp.MustCompile(`^[a-zA-Z0-9_@./:-]+$`)
	plainValue = regexp.MustCompile(`^[a-zA-Z0-9_@./:,+~^<>=* !|-]+$`)
)

func (d *document) add(line int, text, scope, key, value string, kind role) {
	if line <= 0 || text == "" || len(text) > maxText || len(scope) > maxKey || len(key) > maxKey ||
		len(value) > maxKey || !plainKey.MatchString(key) || scope != "" && !plainKey.MatchString(scope) ||
		!plainValue.MatchString(value) || strings.ContainsAny(text, "\r\n") || strings.Contains(value, "://") ||
		kind == setting && strings.Contains(value, "=") {
		return
	}
	// A generic name/value pair can carry a password under a sibling
	// field. Skip these instead of exposing values without their key.
	if strings.EqualFold(key, "value") || sensitive.MatchString(scope+"."+key) ||
		sensitive.MatchString(value) || secretfilter.CheckText("setting", text) != nil {
		return
	}
	row := declaration{key: key, scope: scope, line: line, text: text, role: kind}
	if kind == version && strings.EqualFold(key, "version") {
		// In nested manifests the package is the parent of the version
		// field. Score it like a direct dependency declaration.
		if i := strings.LastIndexByte(scope, '.'); i > 0 && dependencyGroup(scope[:i]) {
			row.subject = scope[i+1:]
		}
	}
	if kind == image || kind == dependency && key == "uses" {
		row.subject, _, _ = strings.Cut(value, "@")
		if i := strings.LastIndexByte(row.subject, ':'); i > strings.LastIndexByte(row.subject, '/') {
			row.subject = row.subject[:i]
		}
	}
	d.rows = append(d.rows, row)
}

func child(scope, key string) string {
	if key == "" {
		return scope
	}
	if scope == "" {
		return key
	}
	return scope + "." + key
}

// Roles describe the declaration syntax, independent of the request.
func scalarRole(scope, key string) role {
	switch strings.ToLower(key) {
	case "image":
		return image
	case "requires-python":
		return version
	case "uses":
		return dependency
	}
	if strings.HasSuffix(strings.ToLower(key), "version") {
		return version
	}
	if dependencyGroup(scope) {
		return dependency
	}
	return setting
}

func dependencyGroup(scope string) bool {
	last := scope[strings.LastIndexByte(scope, '.')+1:]
	switch strings.ToLower(last) {
	case "dependencies", "devdependencies", "peerdependencies", "optionaldependencies",
		"dev-dependencies", "build-dependencies", "dev_dependencies", "require", "require-dev", "engines":
		return true
	}
	return false
}
