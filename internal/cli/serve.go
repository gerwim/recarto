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
	task := fs.Bool("task-only", false, "offer just get_task_context for clients with native file tools")
	if helped, err := parseFlags(fs, args); helped || err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: recarto serve [--task-only]")
	}
	if *task {
		return mcp.TaskOnly.Serve(ctx, cfg)
	}
	return mcp.AllTools.Serve(ctx, cfg)
}
