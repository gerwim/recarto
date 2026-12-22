package opencode

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// The installed artifact stays a single file, including for runners that
// copy only recarto.js into an isolated configuration directory.
//
//go:embed plugin.js
var pluginTemplate string

func pluginJS(binary string) string {
	return strings.ReplaceAll(pluginTemplate, "__BIN__", jsString(binary))
}

func jsString(s string) string {
	quoted, _ := json.Marshal(s) // strings always have a JSON encoding
	return string(quoted)
}
