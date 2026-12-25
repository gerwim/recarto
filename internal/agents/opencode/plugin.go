package opencode

import (
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/gerwim/recarto/internal/agents"
)

// The installed artifact stays a single file, including for runners that
// copy only recarto.js into an isolated configuration directory.
//
//go:embed plugin.js
var pluginTemplate string

func pluginJS(binary string, p agents.Paths) string {
	flags := p.HookFlags("opencode")
	for i := range flags {
		flags[i] = jsString(flags[i])
	}
	return strings.NewReplacer("__BIN__", jsString(binary), "__HOOK_FLAGS__", strings.Join(flags, ", ")).Replace(pluginTemplate)
}

func jsString(s string) string {
	quoted, _ := json.Marshal(s) // strings always have a JSON encoding
	return string(quoted)
}
