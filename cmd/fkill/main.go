// Command fkill (inspired by npkill) is a terminal UI for surveying and
// cleaning up any folder: overview by type, largest items, stale files,
// duplicate detection, safe (Trash) deletion, and grouping loose files into
// type folders.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"fkill/internal/ui"
)

func main() {
	staleDays := flag.Int("stale-days", 180, "flag files not modified in this many days as stale")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "fkill — folder cleanup TUI (inspired by npkill)\n\n")
		fmt.Fprintf(os.Stderr, "Usage:\n  fkill [flags] [path]\n\n")
		fmt.Fprintf(os.Stderr, "path defaults to the current directory.\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	// flag stops parsing at the first non-flag argument, so anything after the
	// path — including flags the user meant to pass — would be silently ignored.
	if flag.NArg() > 1 {
		fmt.Fprintf(os.Stderr, "unexpected extra arguments: %s\n(flags must come before the path: fkill [flags] [path])\n",
			strings.Join(flag.Args()[1:], " "))
		os.Exit(2)
	}
	if *staleDays < 0 {
		fmt.Fprintln(os.Stderr, "--stale-days must be >= 0")
		os.Exit(2)
	}

	target := "."
	if flag.NArg() > 0 {
		target = flag.Arg(0)
	}
	if abs, err := filepath.Abs(target); err == nil {
		target = abs
	}
	info, err := os.Stat(target)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if !info.IsDir() {
		fmt.Fprintf(os.Stderr, "not a directory: %s\n", target)
		os.Exit(1)
	}

	p := tea.NewProgram(ui.New(target, *staleDays), tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
