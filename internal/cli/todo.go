package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/gerwim/recarto/internal/app"
)

// todoListLimit caps `recarto todo list` output.
const todoListLimit = 50

func parseTodoArgs(w io.Writer, args []string) (sub string, rest []string, helped bool, err error) {
	if len(args) == 0 {
		return "", nil, false, fmt.Errorf("todo: subcommand required (list|done)")
	}
	if isHelpToken(args[0]) || containsHelpToken(args[1:]) {
		_, err := fmt.Fprintln(w, "usage: recarto todo <list | done <id>>")
		return "", nil, true, err
	}
	switch args[0] {
	case "list":
		if len(args) > 1 {
			return "", nil, false, fmt.Errorf("usage: recarto todo list")
		}
		return "list", nil, false, nil
	case "done":
		if len(args) < 2 {
			return "", nil, false, fmt.Errorf("todo done: id required")
		}
		return "done", args[1:], false, nil
	default:
		return "", nil, false, fmt.Errorf("todo: unknown subcommand %q (list|done)", args[0])
	}
}

// Todo dispatches `todo list` and `todo done <id>`.
//
//	recarto todo list            # list active todos for the current branch
//	recarto todo done <id>       # mark a todo done
func Todo(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	sub, rest, helped, err := parseTodoArgs(w, args)
	if helped || err != nil {
		return err
	}
	switch sub {
	case "list":
		return todoList(ctx, a, w)
	case "done":
		return todoDone(ctx, a, w, rest)
	default:
		return fmt.Errorf("todo: unknown subcommand %q (list|done)", sub)
	}
}

func todoList(ctx context.Context, a *app.App, w io.Writer) error {
	todos, err := a.Engine.ActiveTodos(ctx, a.Git.Branch, todoListLimit)
	if err != nil {
		return err
	}
	if len(todos) == 0 {
		fmt.Fprintln(w, "(no open todos)")
		return nil
	}
	for _, r := range todos {
		title := r.Title
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(w, "• %s  %s\n", r.ID, title)
	}
	return nil
}

func todoDone(ctx context.Context, a *app.App, w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("todo done: id required")
	}
	res, found, err := app.ResolveMemoryID(ctx, a.MemoryTargets(), args[0])
	if err != nil {
		return err
	}
	if !found {
		fmt.Fprintf(w, "no active todo with id %s\n", args[0])
		return nil
	}
	ok, err := res.Target.Engine.CompleteTodo(ctx, res.ID)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Fprintf(w, "no active todo with id %s\n", args[0])
		return nil
	}
	fmt.Fprintf(w, "done %s\n", res.ID)
	return nil
}
