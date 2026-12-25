package app

import (
	"os"
	"path/filepath"
	"strconv"

	"github.com/gerwim/recarto/internal/cache"
	"github.com/gerwim/recarto/internal/store"
)

// serveSlots is the directory of repoID's serving slots, next to its store:
// one lock file per slot, each held exclusively by one `recarto serve`.
func serveSlots(repoID string) (string, error) {
	path, err := cache.StorePath(repoID)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "serve"), nil
}

// MarkServing marks a Recarto MCP server as running for repoID on this
// machine until release is called, by locking the lowest slot no one holds.
// The OS drops the lock with its holder, so a crashed server stops counting
// once it has exited. A slot a ServerRunning check is reading counts as held
// and is skipped. Slot files are never removed (see store.LockFile).
func MarkServing(repoID string) (release func(), err error) {
	return takeServerSlot(repoID, "")
}

// MarkCoreServing counts a compact core-catalogue server separately. Hooks for
// clients configured with --core see it, while full-catalogue hooks do not
// advertise non-core tools on its behalf.
func MarkCoreServing(repoID string) (release func(), err error) {
	return takeServerSlot(repoID, "-core")
}

// MarkTaskServing counts a single-tool server separately. It shares the
// store, but hooks must never advertise the full catalogue on its behalf.
func MarkTaskServing(repoID string) (release func(), err error) {
	return takeServerSlot(repoID, "-task")
}

func takeServerSlot(repoID, suffix string) (release func(), err error) {
	dir, err := serveSlots(repoID)
	if err != nil {
		return nil, err
	}
	// The loop ends: a slot past every existing file is new, so only a server
	// racing for that same slot can hold it, and then the next one is tried.
	for n := 0; ; n++ {
		release, ok, err := store.TryLockFile(filepath.Join(dir+suffix, strconv.Itoa(n)+".lock"))
		if err != nil {
			return nil, err
		}
		if ok {
			return release, nil
		}
	}
}

// ServerRunning reports whether a Recarto MCP server marks repoID on this
// machine (MarkServing).
//
// A slot or directory that cannot be read counts as no server: hooks then
// leave out their tool pointers rather than fail or point at tools that may be
// gone. Checks take the shared lock, which other checks share, so concurrent
// checks never count each other as a server.
func ServerRunning(repoID string) bool {
	dir, err := serveSlots(repoID)
	return err == nil && heldSlots(dir, 1) != 0
}

// CoreServerRunning reports whether a full or --core Recarto MCP server marks
// repoID on this machine.
func CoreServerRunning(repoID string) bool {
	dir, err := serveSlots(repoID)
	return err == nil && (heldSlots(dir, 1) != 0 || heldSlots(dir+"-core", 1) != 0)
}

// SharedStore is a performance hint for queries that could be repeated if
// another server updates its counters. Slot checks are not a freshness test.
func SharedStore(repoID string) bool {
	dir, err := serveSlots(repoID)
	if err != nil {
		return true
	}
	n := heldSlots(dir, 2)
	if n < 2 {
		n += heldSlots(dir+"-core", 2-n)
	}
	return n >= 2 || n+heldSlots(dir+"-task", 2-n) >= 2
}

func heldSlots(dir string, limit int) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		release, ok, err := store.TryShareLockFile(filepath.Join(dir, e.Name()))
		if err != nil {
			// An unreadable slot counts as no server held there (see above).
			continue
		}
		if !ok {
			n++
			if n == limit {
				break
			}
			continue
		}
		release()
	}
	return n
}
