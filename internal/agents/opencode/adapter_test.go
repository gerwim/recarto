package opencode

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/agents"
)

func TestDecodeNeutral(t *testing.T) {
	in := strings.NewReader(`{"session_id":"s","file_path":"/a.go","pattern":"x"}`)
	ev, err := Adapter{}.Decode(agents.KindPostEdit, in)
	if err != nil {
		t.Fatal(err)
	}
	if ev.FilePath != "/a.go" || ev.Agent != "opencode" {
		t.Errorf("ev = %+v", ev)
	}
}

func TestDecodeShell(t *testing.T) {
	in := strings.NewReader(`{"session_id":"s","command":"rg Foo","cwd":"/w"}`)
	ev, err := Adapter{}.Decode(agents.KindShell, in)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Command != "rg Foo" || ev.CWD != "/w" {
		t.Errorf("ev = %+v", ev)
	}
}

func TestDecodeAugmentPath(t *testing.T) {
	in := strings.NewReader(`{"session_id":"s","pattern":"Foo","path":"src","cwd":"/w"}`)
	ev, err := Adapter{}.Decode(agents.KindAugment, in)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Pattern != "Foo" || ev.Path != "src" || ev.CWD != "/w" {
		t.Errorf("ev = %+v", ev)
	}
}

func TestEncodeNeutral(t *testing.T) {
	var sb strings.Builder
	if err := (Adapter{}).Encode(agents.KindSessionStart, &sb, agents.Result{Context: "ctx"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sb.String(), `"additionalContext"`) || !strings.Contains(sb.String(), "ctx") {
		t.Errorf("out = %s", sb.String())
	}
	if strings.Contains(sb.String(), "decision") {
		t.Errorf("non-block result carries a decision: %s", sb.String())
	}
}

func TestEncodeStopBlock(t *testing.T) {
	var sb strings.Builder
	if err := (Adapter{}).Encode(agents.KindStop, &sb, agents.Result{Block: true, Reason: "record now"}); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(sb.String()), &got); err != nil {
		t.Fatal(err)
	}
	if got["decision"] != "block" || got["reason"] != "record now" {
		t.Errorf("out = %s", sb.String())
	}
}

func TestPluginJSContainsHooksAndBinary(t *testing.T) {
	js := pluginJS(`/opt/recarto`, agents.Paths{})
	for _, want := range []string{
		`export default { id: "recarto", setup, server };`,
		// OpenCode 2
		`ctx.session.hook("context"`,
		`ctx.tool.hook("execute.after"`,
		"session.execution.succeeded",
		// OpenCode 1
		"experimental.chat.messages.transform",
		`"file.edited"`,
		`"tool.execute.after"`,
		`["hook", event, "--agent", "opencode"]`,
		`const BIN = "/opt/recarto";`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("plugin missing %q", want)
		}
	}
	if strings.Contains(js, "__BIN__") {
		t.Errorf("binary placeholder not substituted:\n%s", js)
	}
}

func TestJSStringEscapesWindowsPath(t *testing.T) {
	got := jsString(`C:\bin\recarto.exe`)
	if got != `"C:\\bin\\recarto.exe"` {
		t.Errorf("jsString = %s", got)
	}
}

func TestDecodeRead(t *testing.T) {
	for name, c := range map[string]struct {
		payload     string
		ranged      bool
		first, last int
	}{
		"opencode 2": {`{"file_path":"/x.go","offset":10,"limit":3,"tool_result":"Read file x.go, lines 10-12\n10: a\n11: \n12: c\n\n[Output truncated. Continue reading with offset: 13]"}`, true, 10, 12},
		"opencode 1": {`{"file_path":"/x.go","tool_result":"<path>/x.go</path>\n<type>file</type>\n<content>\n1: x\n2: y\n\n(End of file - total 2 lines)\n</content>"}`, false, 1, 2},
	} {
		ev, err := Adapter{}.Decode(agents.KindPostRead, strings.NewReader(c.payload))
		if err != nil {
			t.Fatal(err)
		}
		if ev.ReadRanged != c.ranged || ev.ReadFirst != c.first || ev.ReadLast != c.last {
			t.Errorf("%s: ranged %v lines %d-%d, want %v %d-%d", name, ev.ReadRanged, ev.ReadFirst, ev.ReadLast, c.ranged, c.first, c.last)
		}
	}
}
