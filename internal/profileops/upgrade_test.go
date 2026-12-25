package profileops

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestParseOutdatedSpecsValidAndSorted(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
		"ruff": {"current": "0.17.8", "latest": "0.18.0", "bump": "0.17.9"},
		"github:fmind/cli": {"current": "7.0.0", "latest": "7.0.1"},
		"go": {"current": "1.27.5", "latest": "1.27.9", "bump": ""}
	}`)

	got, err := ParseOutdatedSpecs(raw)
	if err != nil {
		t.Fatalf("ParseOutdatedSpecs: %v", err)
	}
	want := []string{"github:fmind/cli@7.0.1", "go@1.27.9", "ruff@0.17.9"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestParseOutdatedSpecsEmptyObject(t *testing.T) {
	t.Parallel()
	got, err := ParseOutdatedSpecs([]byte(`{}`))
	if err != nil {
		t.Fatalf("ParseOutdatedSpecs: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty specs, got %v", got)
	}
}

func TestParseOutdatedSpecsRejectsInvalidAndInjection(t *testing.T) {
	t.Parallel()
	cases := []string{
		`[]`,
		`null`,
		`{"--flag": {"latest": "1.0.0"}}`,
		`{"tool": {"latest": "--evil"}}`,
		`{"tool;id": {"latest": "1.0.0"}}`,
		`{"tool": {"latest": "1.0.0 && id"}}`,
		`{"tool": {"latest": ""}}`,
		`{"tool": null}`,
		`{"tool": {"latest": 123}}`,
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseOutdatedSpecs([]byte(raw)); err == nil {
				t.Fatalf("expected error for %s", raw)
			}
		})
	}
}

func TestUpgradeMiseInvocations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub used for offline mise execution test")
	}

	writeStub := func(t *testing.T, dir, outdatedJSON, failCmd string) string {
		t.Helper()
		logPath := filepath.Join(dir, "calls.log")
		script := "#!/bin/sh\n" +
			"printf '[%s]' \"$@\" >> " + "'" + logPath + "'\n" +
			"printf '\\n' >> " + "'" + logPath + "'\n" +
			"if [ \"$1\" = \"" + failCmd + "\" ]; then\n" +
			"  echo 'stub-err' >&2\n" +
			"  exit 1\n" +
			"fi\n" +
			"if [ \"$1\" = \"outdated\" ]; then\n" +
			"  printf '%s' '" + outdatedJSON + "'\n" +
			"  exit 0\n" +
			"fi\n" +
			"echo \"stub-out:$1\"\n"
		binPath := filepath.Join(dir, "mise")
		if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
			t.Fatalf("write stub mise: %v", err)
		}
		return logPath
	}

	t.Run("upgrades sorted specs and forwards streams", func(t *testing.T) {
		dir := t.TempDir()
		logPath := writeStub(t, dir, `{"go":{"latest":"1.28.0","bump":"1.27.6"},"arbitre":{"latest":"3.1.1"}}`, "none")
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		var out, errBuf bytes.Buffer
		if err := UpgradeMise(t.Context(), &out, &errBuf); err != nil {
			t.Fatalf("UpgradeMise: %v", err)
		}
		calls, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		wantCalls := "[outdated][--bump][--no-global][--json]\n[lock][--yes][--][arbitre@3.1.1][go@1.27.6]\n[install]\n"
		if string(calls) != wantCalls {
			t.Fatalf("calls:\ngot:\n%s\nwant:\n%s", calls, wantCalls)
		}
		if !strings.Contains(out.String(), "stub-out:lock") || !strings.Contains(out.String(), "stub-out:install") {
			t.Fatalf("expected forwarded stdout, got %q", out.String())
		}
	})

	t.Run("no-op when nothing outdated", func(t *testing.T) {
		dir := t.TempDir()
		logPath := writeStub(t, dir, `{}`, "none")
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		var out, errBuf bytes.Buffer
		if err := UpgradeMise(t.Context(), &out, &errBuf); err != nil {
			t.Fatalf("UpgradeMise: %v", err)
		}
		calls, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		if string(calls) != "[outdated][--bump][--no-global][--json]\n" {
			t.Fatalf("unexpected calls for empty outdated: %q", calls)
		}
	})

	for _, tc := range []struct {
		failCmd   string
		wantCalls string
	}{
		{"outdated", "[outdated][--bump][--no-global][--json]\n"},
		{"lock", "[outdated][--bump][--no-global][--json]\n[lock][--yes][--][arbitre@3.1.1]\n"},
		{"install", "[outdated][--bump][--no-global][--json]\n[lock][--yes][--][arbitre@3.1.1]\n[install]\n"},
	} {
		t.Run("propagates error from "+tc.failCmd, func(t *testing.T) {
			dir := t.TempDir()
			logPath := writeStub(t, dir, `{"arbitre":{"latest":"3.1.1"}}`, tc.failCmd)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

			var out, errBuf bytes.Buffer
			err := UpgradeMise(t.Context(), &out, &errBuf)
			if err == nil || !strings.Contains(err.Error(), "run mise "+tc.failCmd) {
				t.Fatalf("expected run mise %s error, got %v", tc.failCmd, err)
			}
			if !strings.Contains(errBuf.String(), "stub-err") {
				t.Fatalf("expected stderr forwarding, got %q", errBuf.String())
			}
			calls, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatalf("read log: %v", readErr)
			}
			if string(calls) != tc.wantCalls {
				t.Fatalf("calls:\ngot:\n%s\nwant:\n%s", calls, tc.wantCalls)
			}
		})
	}
}
