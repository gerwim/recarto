package parse

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed queries/*.scm
var queryFiles embed.FS

func querySource(lang string) (string, error) {
	parts := []string{lang}
	switch lang {
	case "objc":
		parts = []string{"c", "objc"}
	case "cpp":
		parts = []string{"c", "cpp"}
	case "vue", "svelte":
		parts = []string{"component"}
	case "javascript":
		parts = []string{"web", "javascript", "jsx"}
	case "typescript":
		parts = []string{"web", "typescript"}
	case "tsx":
		parts = []string{"web", "typescript", "jsx"}
	}
	var out strings.Builder
	for _, part := range parts {
		b, err := queryFiles.ReadFile("queries/" + part + ".scm")
		if err != nil {
			return "", fmt.Errorf("query for %s: %w", lang, err)
		}
		out.Write(b)
		out.WriteByte('\n')
	}
	return out.String(), nil
}
