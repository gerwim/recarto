package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestServeFlagsBeforeStdio(t *testing.T) {
	var out bytes.Buffer
	if err := Run([]string{"serve", "--help"}, &out); err != nil || !strings.Contains(out.String(), "task-only") {
		t.Errorf("missing help: %s (%v)", out.String(), err)
	}
	for _, args := range [][]string{{"serve", "--tasks-ony"}, {"serve", "--task-only", "extra"}} {
		if err := Run(args, &out); err == nil {
			t.Errorf("unexpectedly accepted %q", args)
		}
	}
}
