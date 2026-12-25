package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunHelpAndUsageErrors(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		var out, errBuf bytes.Buffer
		if code := run(t.Context(), args, &out, &errBuf); code != 0 {
			t.Errorf("run(%v) = %d, want 0 (stderr=%q)", args, code, errBuf.String())
		}
	}

	for _, args := range [][]string{
		{},
		{"unknown"},
		{"update-articles", "--source", ""},
		{"update-articles", "--readme", ""},
		{"update-articles", "--limit", "0"},
		{"update-articles", "--limit", "-1"},
		{"update-articles", "--limit", "abc"},
		{"update-articles", "--bad-flag"},
		{"update-articles", "extra"},
		{"upgrade-mise", "extra"},
	} {
		var out, errBuf bytes.Buffer
		if code := run(t.Context(), args, &out, &errBuf); code != 2 {
			t.Errorf("run(%v) = %d, want 2 (stderr=%q)", args, code, errBuf.String())
		}
	}

	for _, args := range [][]string{{"update-articles", "--help"}, {"upgrade-mise", "--help"}} {
		var out, errBuf bytes.Buffer
		if code := run(t.Context(), args, &out, &errBuf); code != 0 {
			t.Errorf("run(%v) = %d, want 0", args, code)
		}
	}
}

func TestRunUpdateArticlesCheckAndWrite(t *testing.T) {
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
	if code := run(t.Context(), []string{"update-articles", "--source", source, "--readme", readme, "--check"}, &out, &errBuf); code != 1 {
		t.Fatalf("stale --check exit = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "is out of date.") {
		t.Fatalf("expected out-of-date message, got %q", errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"update-articles", "--source", source, "--readme", readme, "--limit", "1"}, &out, &errBuf); code != 0 {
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
	if code := run(t.Context(), []string{"update-articles", "--source", source, "--readme", readme, "--limit", "1", "--check"}, &out, &errBuf); code != 0 {
		t.Fatalf("clean --check exit = %d, want 0 (stderr=%q)", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"update-articles", "--source", filepath.Join(dir, "missing.json"), "--readme", readme}, &out, &errBuf); code != 1 {
		t.Fatalf("missing source exit = %d, want 1", code)
	}
	if !strings.HasPrefix(errBuf.String(), "error:") {
		t.Fatalf("expected error prefix, got %q", errBuf.String())
	}
}
