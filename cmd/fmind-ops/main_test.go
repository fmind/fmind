package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunHelpAndUsageErrors(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"-h"}} {
		var out, errBuf bytes.Buffer
		if code := run(t.Context(), args, &out, &errBuf); code != 0 {
			t.Errorf("run(%v) = %d, want 0 (stderr=%q)", args, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "usage: fmind-ops [flags]") {
			t.Errorf("run(%v): expected help text on stdout, got %q", args, out.String())
		}
		if errBuf.Len() != 0 {
			t.Errorf("run(%v): expected empty stderr on help, got %q", args, errBuf.String())
		}
	}

	for _, args := range [][]string{
		{"--source", ""},
		{"--readme", ""},
		{"--limit", "0"},
		{"--limit", "-1"},
		{"--limit", "abc"},
		{"--bad-flag"},
		{"extra"},
	} {
		var out, errBuf bytes.Buffer
		if code := run(t.Context(), args, &out, &errBuf); code != 2 {
			t.Errorf("run(%v) = %d, want 2 (stderr=%q)", args, code, errBuf.String())
		}
		if out.Len() != 0 {
			t.Errorf("run(%v): expected empty stdout on usage error, got %q", args, out.String())
		}
		if errBuf.Len() == 0 {
			t.Errorf("run(%v): expected error message on stderr, got empty", args)
		}
	}
}

func TestRunCheckAndWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := filepath.Join(dir, "profile.json")
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(source, []byte(`{"articles":[{"date":"2026-09-20","slug":"newer","title":"Newer","url":"https://www.fmind.dev/articles/newer/"},{"date":"2026-08-01","slug":"older","title":"Older","url":"https://www.fmind.dev/articles/older/"}]}`), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	stale := "<!-- articles:start -->\n\n- stale\n\n<!-- articles:end -->\n"
	if err := os.WriteFile(readme, []byte(stale), 0o600); err != nil {
		t.Fatalf("write readme: %v", err)
	}

	var out, errBuf bytes.Buffer
	if code := run(t.Context(), []string{"--source", source, "--readme", readme, "--check"}, &out, &errBuf); code != 1 {
		t.Fatalf("stale --check exit = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "is out of date.") {
		t.Fatalf("expected out-of-date message, got %q", errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"--source", source, "--readme", readme, "--limit", "1"}, &out, &errBuf); code != 0 {
		t.Fatalf("update exit = %d, want 0 (stderr=%q)", code, errBuf.String())
	}
	content, err := os.ReadFile(readme)
	if err != nil {
		t.Fatalf("read readme: %v", err)
	}
	if !strings.Contains(string(content), "Newer") || strings.Contains(string(content), "Older") {
		t.Fatalf("unexpected readme content: %s", content)
	}

	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"--source", source, "--readme", readme, "--limit", "1", "--check"}, &out, &errBuf); code != 0 {
		t.Fatalf("clean --check exit = %d, want 0 (stderr=%q)", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"--source", filepath.Join(dir, "missing.json"), "--readme", readme}, &out, &errBuf); code != 1 {
		t.Fatalf("missing source exit = %d, want 1", code)
	}
	if !strings.HasPrefix(errBuf.String(), "error:") {
		t.Fatalf("expected error prefix, got %q", errBuf.String())
	}
}

func TestCLIBinarySmoke(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bin := filepath.Join(dir, "fmind-ops")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}

	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fmind-ops binary: %v\n%s", err, out)
	}

	cleanEnv := []string{"HOME=" + dir}
	if pathEnv, ok := os.LookupEnv("PATH"); ok {
		cleanEnv = append(cleanEnv, "PATH="+pathEnv)
	}
	runBin := func(args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Env = cleanEnv
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err == nil {
			return outBuf.String(), errBuf.String(), 0
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return outBuf.String(), errBuf.String(), exitErr.ExitCode()
		}
		t.Fatalf("run %v: %v", args, err)
		return "", "", -1
	}

	stdout, stderr, code := runBin("--help")
	if code != 0 || !strings.Contains(stdout, "usage: fmind-ops [flags]") || stderr != "" {
		t.Fatalf("--help got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	stdout, stderr, code = runBin("unexpected")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "unexpected arguments") {
		t.Fatalf("unexpected arg got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	source := filepath.Join(dir, "profile.json")
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(source, []byte(`{"articles":[{"date":"2026-09-20","slug":"ok","title":"Ok","url":"https://www.fmind.dev/articles/ok/"}]}`), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if err := os.WriteFile(readme, []byte("<!-- articles:start -->\n\n- stale\n\n<!-- articles:end -->\n"), 0o600); err != nil {
		t.Fatalf("write readme: %v", err)
	}

	stdout, stderr, code = runBin("--source", source, "--readme", readme, "--check")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "is out of date.") {
		t.Fatalf("stale --check got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	stdout, stderr, code = runBin("--source", source, "--readme", readme)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("write got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	stdout, stderr, code = runBin("--source", source, "--readme", readme, "--check")
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("clean --check got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
