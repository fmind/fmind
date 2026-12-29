// Command fmind-ops maintains the profile README article list.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fmind-ops", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	source := fs.String("source", defaultSource, "Profile JSON URL or local file path.")
	readme := fs.String("readme", "README.md", "Target Markdown file.")
	limit := fs.Int("limit", 3, "Number of articles to include.")
	check := fs.Bool("check", false, "Exit 1 if README.md would change.")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout, fs)
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "error: %v\n\n", err)
		printUsage(stderr, fs)
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "error: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if *source == "" {
		_, _ = fmt.Fprintln(stderr, "error: --source must not be empty")
		return 2
	}
	if *readme == "" {
		_, _ = fmt.Fprintln(stderr, "error: --readme must not be empty")
		return 2
	}
	if *limit <= 0 {
		_, _ = fmt.Fprintf(stderr, "error: --limit must be a positive integer, got %d\n", *limit)
		return 2
	}

	changed, err := updateReadme(ctx, updateOptions{
		source:     *source,
		readmePath: *readme,
		limit:      *limit,
		checkOnly:  *check,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if *check && changed {
		_, _ = fmt.Fprintf(stderr, "%s is out of date.\n", *readme)
		return 1
	}
	return 0
}

func printUsage(w io.Writer, fs *flag.FlagSet) {
	_, _ = fmt.Fprintln(w, "usage: fmind-ops [flags]")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "Refresh the Latest articles block in README.md from www.fmind.dev.")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "flags:")
	fs.SetOutput(w)
	fs.PrintDefaults()
}
