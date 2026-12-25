package cli

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/mcp"
)

// Serve selects the tool catalogue before opening any stores. The running
// server owns stdout, so only command-line help goes to out.
func Serve(ctx context.Context, cfg app.Config, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("recarto serve", flag.ContinueOnError)
	fs.SetOutput(out)
	core := fs.Bool("core", false, "offer the compact 8-tool core catalogue to save schema tokens")
	task := fs.Bool("task-only", false, "offer just get_task_context for clients with native file tools")
	if helped, err := parseFlags(fs, args); helped || err != nil {
		return err
	}
	if fs.NArg() != 0 || (*core && *task) {
		return fmt.Errorf("usage: recarto serve [--core | --task-only]")
	}
	if *task {
		return mcp.TaskOnly.Serve(ctx, cfg)
	}
	if *core {
		return mcp.CoreTools.Serve(ctx, cfg)
	}
	return mcp.AllTools.Serve(ctx, cfg)
}
