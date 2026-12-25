package cli

import (
	"errors"
	"os"
	"testing"

	"github.com/gerwim/recarto/internal/agents"
)

func TestMain(m *testing.M) {
	// Most CLI fixtures are standalone. A host sync account would add
	// outbox entries and protect the fixtures from compaction. Tests of
	// sync and workspace behavior supply their own settings and servers.
	for _, k := range []string{"RECARTO_SYNC_URL", "RECARTO_SYNC_KEY", "RECARTO_SYNC_REPO", "RECARTO_WORKSPACE", "RECARTO_REPOS"} {
		if err := os.Unsetenv(k); err != nil {
			panic(err)
		}
	}
	// A hook run by a test would otherwise start `<test binary> warm`, which
	// reruns the package's tests.
	startWarm = func(warmRun) error { return nil }
	startIndex = func(string, string) (<-chan error, error) { return nil, errors.New("tests start no index process") }
	// Tests must not start the host's own `claude`.
	claudeCodeNote = func() string { return "" }
	claudeCodeWarning = func(agents.Paths) string { return "" }
	os.Exit(m.Run())
}
