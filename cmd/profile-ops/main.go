// Command profile-ops maintains the profile README article list and mise pins.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/fmind/fmind/internal/profileops"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	case "update-articles":
		return runUpdateArticles(ctx, args[1:], stderr)
	case "upgrade-mise":
		return runUpgradeMise(ctx, args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "error: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func runUpdateArticles(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("update-articles", flag.ContinueOnError)
	fs.SetOutput(stderr)

	source := fs.String("source", profileops.DefaultSource, "Profile JSON URL or local file path.")
	readme := fs.String("readme", "README.md", "Target Markdown file.")
	limit := fs.Int("limit", 3, "Number of articles to include.")
	check := fs.Bool("check", false, "Exit 1 if README.md would change.")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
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

	changed, err := profileops.UpdateReadme(ctx, profileops.UpdateOptions{
		Source:     *source,
		ReadmePath: *readme,
		Limit:      *limit,
		CheckOnly:  *check,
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

func runUpgradeMise(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("upgrade-mise", flag.ContinueOnError)
	fs.SetOutput(stderr)

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "error: unexpected arguments: %v\n", fs.Args())
		return 2
	}

	if err := profileops.UpgradeMise(ctx, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: profile-ops <command> [flags]")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "commands:")
	_, _ = fmt.Fprintln(w, "  update-articles  Refresh the Latest articles block in README.md")
	_, _ = fmt.Fprintln(w, "  upgrade-mise     Lock and install outdated mise tools safely")
}
