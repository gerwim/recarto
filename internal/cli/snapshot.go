package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/snapshot"
)

// Snapshot exports or imports the committable team-memory file.
//
//	recarto snapshot export   # write .recarto/memory.jsonl
//	recarto snapshot import   # merge .recarto/memory.jsonl into the local store
func Snapshot(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: recarto snapshot export|import")
	}
	worktree := a.Git.Worktree
	path := snapshot.Path(worktree)
	switch args[0] {
	case "export":
		n, err := snapshot.WriteFile(ctx, a.Engine, worktree)
		if err != nil {
			return fmt.Errorf("export %s: %w", path, err)
		}
		_, err = fmt.Fprintf(w, "exported %d memories to %s\n", n, path)
		return err
	case "import":
		f, err := snapshot.Open(worktree)
		if err != nil {
			return fmt.Errorf("open %s: %w", path, err)
		}
		defer func() { _ = f.Close() }()
		ins, rein, skip, err := snapshot.Import(ctx, a.Engine, f)
		if err != nil {
			return fmt.Errorf("import %s: %w", path, err)
		}
		_, err = fmt.Fprintf(w, "imported %s: %d new, %d reinforced, %d skipped\n", path, ins, rein, skip)
		return err
	default:
		return fmt.Errorf("unknown snapshot subcommand %q (export|import)", args[0])
	}
}
