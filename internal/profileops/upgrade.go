package profileops

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
)

var (
	toolKeyRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)
	toolVerRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

type outdatedEntry struct {
	Bump   *string `json:"bump"`
	Latest *string `json:"latest"`
}

// ParseOutdatedSpecs validates mise outdated JSON and returns sorted tool@version specs.
func ParseOutdatedSpecs(raw []byte) ([]string, error) {
	var data map[string]*outdatedEntry
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("parse mise outdated JSON: %w", err)
	}
	if data == nil {
		return nil, errors.New("expected JSON object from mise outdated")
	}

	specs := make([]string, 0, len(data))
	for key, entry := range data {
		if entry == nil {
			return nil, fmt.Errorf("missing version metadata for tool %q", key)
		}
		ver := pickVersion(entry)
		if !toolKeyRE.MatchString(key) || !toolVerRE.MatchString(ver) {
			return nil, fmt.Errorf("invalid upgrade spec %q@%q", key, ver)
		}
		specs = append(specs, key+"@"+ver)
	}
	slices.Sort(specs)
	return specs, nil
}

// UpgradeMise locks and installs outdated project mise tools using validated specs.
func UpgradeMise(ctx context.Context, stdout, stderr io.Writer) error {
	outCmd := exec.CommandContext(ctx, "mise", "outdated", "--bump", "--no-global", "--json")
	outCmd.Stderr = stderr
	out, err := outCmd.Output()
	if err != nil {
		return fmt.Errorf("run mise outdated: %w", err)
	}

	specs, err := ParseOutdatedSpecs(out)
	if err != nil {
		return err
	}
	if len(specs) == 0 {
		return nil
	}

	lockArgs := append([]string{"lock", "--yes", "--"}, specs...)
	//nolint:gosec // Every element of specs is validated against strict toolKeyRE and toolVerRE allowlists and passed after --.
	lockCmd := exec.CommandContext(ctx, "mise", lockArgs...)
	lockCmd.Stdout = stdout
	lockCmd.Stderr = stderr
	if err := lockCmd.Run(); err != nil {
		return fmt.Errorf("run mise lock: %w", err)
	}

	installCmd := exec.CommandContext(ctx, "mise", "install")
	installCmd.Stdout = stdout
	installCmd.Stderr = stderr
	if err := installCmd.Run(); err != nil {
		return fmt.Errorf("run mise install: %w", err)
	}
	return nil
}

func pickVersion(entry *outdatedEntry) string {
	if entry.Bump != nil && *entry.Bump != "" {
		return *entry.Bump
	}
	if entry.Latest != nil && *entry.Latest != "" {
		return *entry.Latest
	}
	return ""
}
