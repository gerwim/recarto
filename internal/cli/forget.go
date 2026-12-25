package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/gerwim/recarto/internal/app"
)

func parseForgetArgs(w io.Writer, args []string) (id, reason string, helped bool, err error) {
	if len(args) == 0 {
		return "", "", false, fmt.Errorf("forget: id required")
	}
	if isHelpToken(args[0]) {
		_, err := fmt.Fprintln(w, "usage: recarto forget <id> [reason...]")
		return "", "", true, err
	}
	return args[0], strings.Join(args[1:], " "), false, nil
}

// Forget hard-deletes a memory by id — the CLI counterpart of the forget_memory
// MCP tool and the inverse of `remember`. Any trailing words are an advisory
// reason (matching the tool's Reason arg); it is not persisted, since the row is
// gone. Deleting an unknown id is a no-op, reported as such.
//
//	recarto forget <id> [reason...]
func Forget(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	id, reason, helped, err := parseForgetArgs(w, args)
	if helped || err != nil {
		return err
	}
	res, found, err := app.ResolveMemoryID(ctx, a.MemoryTargets(), id)
	if err != nil {
		return err
	}
	if !found {
		fmt.Fprintf(w, "no memory with id %s\n", id)
		return nil
	}
	ok, err := res.Target.Engine.Forget(ctx, res.ID, reason)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Fprintf(w, "no memory with id %s\n", id)
		return nil
	}
	fmt.Fprintf(w, "forgotten %s\n", res.ID)
	return nil
}
