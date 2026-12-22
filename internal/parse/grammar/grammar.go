// Package grammar maps source paths to the same Tree-sitter languages for
// indexing, file discovery and the astdump development tool.
package grammar

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	tssql "github.com/DerekStride/tree-sitter-sql/bindings/go"
	tsdart "github.com/UserNobody14/tree-sitter-dart/bindings/go"
	tserlang "github.com/alexaandru/go-sitter-forest/erlang"
	tsgraphql "github.com/alexaandru/go-sitter-forest/graphql"
	tspowershell "github.com/alexaandru/go-sitter-forest/powershell"
	tsswift "github.com/alexaandru/go-sitter-forest/swift"
	tsvue "github.com/alexaandru/go-sitter-forest/vue"
	tsproto "github.com/coder3101/tree-sitter-proto/bindings/go"
	tselixir "github.com/elixir-lang/tree-sitter-elixir/bindings/go"
	tsfsharp "github.com/ionide/tree-sitter-fsharp/bindings/go"
	tsr "github.com/r-lib/tree-sitter-r/bindings/go"
	tshcl "github.com/tree-sitter-grammars/tree-sitter-hcl/bindings/go"
	tskotlin "github.com/tree-sitter-grammars/tree-sitter-kotlin/bindings/go"
	tslua "github.com/tree-sitter-grammars/tree-sitter-lua/bindings/go"
	tsobjc "github.com/tree-sitter-grammars/tree-sitter-objc/bindings/go"
	tssvelte "github.com/tree-sitter-grammars/tree-sitter-svelte/bindings/go"
	tszig "github.com/tree-sitter-grammars/tree-sitter-zig/bindings/go"
	sitter "github.com/tree-sitter/go-tree-sitter"
	tsbash "github.com/tree-sitter/tree-sitter-bash/bindings/go"
	tscsharp "github.com/tree-sitter/tree-sitter-c-sharp/bindings/go"
	tsc "github.com/tree-sitter/tree-sitter-c/bindings/go"
	tscpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"
	tsgo "github.com/tree-sitter/tree-sitter-go/bindings/go"
	tshaskell "github.com/tree-sitter/tree-sitter-haskell/bindings/go"
	tsjava "github.com/tree-sitter/tree-sitter-java/bindings/go"
	tsjavascript "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	tsjulia "github.com/tree-sitter/tree-sitter-julia/bindings/go"
	tsocaml "github.com/tree-sitter/tree-sitter-ocaml/bindings/go"
	tsphp "github.com/tree-sitter/tree-sitter-php/bindings/go"
	tspython "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tsruby "github.com/tree-sitter/tree-sitter-ruby/bindings/go"
	tsrust "github.com/tree-sitter/tree-sitter-rust/bindings/go"
	tsscala "github.com/tree-sitter/tree-sitter-scala/bindings/go"
	tstypescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

type language struct {
	grammar *sitter.Language
	files   string // dot-prefixed extensions or exact basenames
}

// Grammar descriptors are immutable. Only the small descriptor is shared,
// never a parser, query cursor or parse tree.
var languages = map[string]language{
	"bash":       {sitter.NewLanguage(tsbash.Language()), ".sh .bash .bashrc .bash_profile .bash_aliases"},
	"c":          {sitter.NewLanguage(tsc.Language()), ".c .h"},
	"cpp":        {sitter.NewLanguage(tscpp.Language()), ".cpp .cxx .cc .c++ .hpp .hxx .hh .h++ .ipp .tpp .ixx .cppm .C .H"},
	"csharp":     {sitter.NewLanguage(tscsharp.Language()), ".cs .csx"},
	"dart":       {sitter.NewLanguage(tsdart.Language()), ".dart"},
	"elixir":     {sitter.NewLanguage(tselixir.Language()), ".ex .exs"},
	"erlang":     {sitter.NewLanguage(tserlang.GetLanguage()), ".erl .hrl .escript"},
	"fsharp":     {sitter.NewLanguage(tsfsharp.Language()), ".fs .fsx"},
	"go":         {sitter.NewLanguage(tsgo.Language()), ".go"},
	"graphql":    {sitter.NewLanguage(tsgraphql.GetLanguage()), ".graphql .gql .graphqls"},
	"haskell":    {sitter.NewLanguage(tshaskell.Language()), ".hs"},
	"hcl":        {sitter.NewLanguage(tshcl.Language()), ".hcl .tf .tfvars"},
	"java":       {sitter.NewLanguage(tsjava.Language()), ".java"},
	"javascript": {sitter.NewLanguage(tsjavascript.Language()), ".js .mjs .cjs .jsx"},
	"julia":      {sitter.NewLanguage(tsjulia.Language()), ".jl"},
	"kotlin":     {sitter.NewLanguage(tskotlin.Language()), ".kt .kts"},
	"lua":        {sitter.NewLanguage(tslua.Language()), ".lua"},
	"objc":       {sitter.NewLanguage(tsobjc.Language()), ".m"},
	"ocaml":      {sitter.NewLanguage(tsocaml.LanguageOCaml()), ".ml"},
	"php":        {sitter.NewLanguage(tsphp.LanguagePHP()), ".php .php3 .php4 .php5 .php7 .php8 .phtml"},
	"powershell": {sitter.NewLanguage(tspowershell.GetLanguage()), ".ps1 .psm1"},
	"proto":      {sitter.NewLanguage(tsproto.Language()), ".proto"},
	"python":     {sitter.NewLanguage(tspython.Language()), ".py .pyw"},
	"r":          {sitter.NewLanguage(tsr.Language()), ".r"},
	"ruby":       {sitter.NewLanguage(tsruby.Language()), ".rb .rake .gemspec .ru Gemfile Rakefile Podfile Vagrantfile Fastfile Brewfile Guardfile"},
	"rust":       {sitter.NewLanguage(tsrust.Language()), ".rs"},
	"scala":      {sitter.NewLanguage(tsscala.Language()), ".scala"},
	"sql":        {sitter.NewLanguage(tssql.Language()), ".sql"},
	"svelte":     {sitter.NewLanguage(tssvelte.Language()), ".svelte"},
	"swift":      {sitter.NewLanguage(tsswift.GetLanguage()), ".swift"},
	"tsx":        {sitter.NewLanguage(tstypescript.LanguageTSX()), ".tsx"},
	"typescript": {sitter.NewLanguage(tstypescript.LanguageTypescript()), ".ts .mts .cts"},
	"vue":        {sitter.NewLanguage(tsvue.GetLanguage()), ".vue"},
	"zig":        {sitter.NewLanguage(tszig.Language()), ".zig"},
}

var byFilename = func() map[string]string {
	out := map[string]string{}
	for id, lang := range languages {
		for _, name := range strings.Fields(lang.files) {
			if out[name] != "" {
				panic("duplicate language file pattern: " + name)
			}
			out[name] = id
		}
	}
	return out
}()

// ForPath reports the language id of a source file. Stubs (.pyi) are
// intentionally excluded because their definitions duplicate .py files.
func ForPath(path string) (string, bool) {
	if id, ok := byFilename[filepath.Base(path)]; ok {
		return id, true
	}
	ext := filepath.Ext(path)
	// Upper-case .C and .H are traditional C++ suffixes on Unix.
	if id, ok := byFilename[ext]; ok {
		return id, true
	}
	id, ok := byFilename[strings.ToLower(ext)]
	return id, ok
}

// FilePatterns lists extensions and exact filenames recognized for id.
func FilePatterns(id string) []string { return strings.Fields(languages[id].files) }

// IDs is the sorted set of supported language ids, including dialects.
func IDs() []string { return slices.Sorted(maps.Keys(languages)) }

// Lookup returns a static grammar, or nil for an unknown language id.
func Lookup(id string) *sitter.Language { return languages[id].grammar }
