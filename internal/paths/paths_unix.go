//go:build !windows

package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func defaultConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".config", "huddle"), nil
}

func defaultRuntimeDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return filepath.Join(xdg, "huddle"), nil
	}
	return fmt.Sprintf("/tmp/huddle-%d", os.Getuid()), nil
}

func defaultRelayDir() (string, error) {
	return fmt.Sprintf("/tmp/huddle-%d/relay", os.Getuid()), nil
}

func ensureDir(dir string, perm os.FileMode) error {
	if err := os.MkdirAll(dir, perm); err != nil {
		return err
	}
	if err := os.Chmod(dir, perm); err != nil {
		return err
	}
	return nil
}
