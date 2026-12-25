package graph

import (
	"path"
	"slices"
	"strings"
)

// generatedDirs are path segments that, when one names a directory in a file's
// path, mark every file beneath as machine-generated output (GraphQL/codegen,
// Relay-style __generated__).
var generatedDirs = map[string]bool{
	"generated":     true,
	"__generated__": true,
}

// generatedSuffixes are well-known generated filename suffixes across ecosystems
// (protobuf, gRPC, dart/csharp codegen, minified bundles, WinForms designers).
var generatedSuffixes = []string{
	".pb.go", ".pb.cc", ".pb.h", ".pb.py",
	"_pb2.py", "_pb2_grpc.py",
	".g.dart", ".g.cs", ".g.ts",
	".designer.cs",
	".min.js", ".min.css",
}

// isGeneratedPath reports whether a repo-relative path looks machine-generated.
//
// Detection is purely path-based (no file content) so it is cheap enough to run
// per result at query time and needs no schema change or re-index. It is
// deliberately conservative — only unambiguous conventions match — because a
// false positive demotes hand-written code, which would be a quality regression.
// "generator.go" and "src/codegeneration/" do NOT match: the directory test is
// on whole path segments, not substrings.
func isGeneratedPath(p string) bool {
	p = strings.ToLower(p)
	for seg := range strings.SplitSeq(p, "/") {
		if generatedDirs[seg] {
			return true
		}
	}
	base := path.Base(p)
	if strings.Contains(base, ".generated.") {
		return true
	}
	if strings.HasPrefix(base, "zz_generated") {
		return true
	}
	return slices.ContainsFunc(generatedSuffixes, func(suf string) bool {
		return strings.HasSuffix(base, suf)
	})
}

// containerKinds are declaration kinds that name a scope rather than a navigable
// unit of code — a C# namespace, a TS internal module, a Rust impl block (named
// after its type, which usually has several). One is re-declared in every file of
// the scope, so a concept query whose terms land in the scope name
// (e.g. "execution pipeline" → namespace App.Execution.Pipeline) otherwise floods
// the page with dozens of identical container rows that crowd out the classes and
// methods the agent actually wants. They are deduped to one (see symbolKey) and
// demoted here so concrete symbols always lead; the container still appears, last.
var containerKinds = map[string]bool{
	"namespace": true,
	"impl":      true,
}

// Keep literal names first, including tests and generated symbols,
// but prefer the declaration of a type over its namespace or impl block.
func demoteNamespaces(in []SearchResult) []SearchResult {
	anyContainer := false
	for i := range in {
		if containerKinds[in[i].Kind] {
			anyContainer = true
			break
		}
	}
	if !anyContainer {
		return in // no-op: preserve the input slice and its order
	}
	head := make([]SearchResult, 0, len(in))
	var tail []SearchResult
	for _, r := range in {
		if containerKinds[r.Kind] {
			tail = append(tail, r)
		} else {
			head = append(head, r)
		}
	}
	return append(head, tail...)
}
