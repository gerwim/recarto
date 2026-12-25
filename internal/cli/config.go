package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/mattn/go-isatty"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/features"
)

// initHint asks for a re-run of recarto init, the only writer of the agent
// instructions: config cannot find every file init wrote.
const initHint = "Re-run recarto init with the same agent, scope and tool options to update the agent instructions."

// hintInit runs change, then prints initHint if it changed the agent
// instructions that the features in the file at path give.
func hintInit(out io.Writer, path string, change func() error) error {
	instructions := func() string {
		s, _ := features.Read(path) // a bad file is reported by change itself
		return agents.Instructions(s)
	}
	before := instructions()
	err := change()
	if instructions() != before {
		if _, perr := fmt.Fprintln(out, initHint); perr != nil {
			return errors.Join(err, perr)
		}
	}
	return err
}

// Config is `recarto config`: the interactive feature list on a terminal,
// else the plain list. list, enable, disable and path work anywhere.
func Config(out io.Writer, args []string) error {
	if len(args) > 0 && (isHelpToken(args[0]) || containsHelpToken(args[1:])) {
		_, err := fmt.Fprintln(out, "usage: recarto config [list | path | enable <feature>... | disable <feature>...]")
		return err
	}
	path, err := features.Path()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		if out == io.Writer(os.Stdout) && isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stdout.Fd()) {
			return hintInit(os.Stdout, path, func() error { return features.Edit(path, os.Stdin, os.Stdout) })
		}
		args = []string{"list"}
	}
	switch sub, names := args[0], args[1:]; sub {
	case "list":
		return configList(out, path)
	case "path":
		_, err := fmt.Fprintln(out, path)
		return err
	case "enable", "disable":
		if len(names) == 0 {
			return fmt.Errorf("config %s: name a feature (recarto config list shows them)", sub)
		}
		changes := features.Set{}
		for _, n := range names {
			f, err := features.Lookup(n)
			if err != nil {
				return fmt.Errorf("config %s: %w", sub, err)
			}
			changes[f] = sub == "enable"
		}
		return hintInit(out, path, func() error {
			if err := features.Save(path, changes); err != nil {
				return err
			}
			for _, f := range features.All() {
				if on, ok := changes[f]; ok {
					fmt.Fprintf(out, "%s: %s\n", f.Key, features.OnOff(on))
				}
			}
			return nil
		})
	}
	return fmt.Errorf("config: unknown subcommand %q (list|enable|disable|path)", args[0])
}

// configList prints every feature with its state, then the config file's
// problems, if any, as the error.
func configList(out io.Writer, path string) error {
	s, readErr := features.Read(path)
	width := 0
	for _, f := range features.All() {
		width = max(width, len(f.Key))
	}
	if _, err := fmt.Fprintln(out, path); err != nil {
		return err
	}
	group := ""
	for _, f := range features.All() {
		if f.Group != group {
			group = f.Group
			if _, err := fmt.Fprintf(out, "\n%s\n", group); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(out, "  %-3s  %-*s  %s\n", features.OnOff(s.On(f)), width, f.Key, f.Desc); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(out, "\nSwitch with recarto config enable|disable <feature>, or run recarto config in a terminal."); err != nil {
		return err
	}
	return readErr
}
