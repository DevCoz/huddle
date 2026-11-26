//go:build windows

package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func defaultConfigDir() (string, error) {
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
		return filepath.Join(appData, "huddle"), nil
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve APPDATA: %w", err)
	}
	return filepath.Join(cfg, "huddle"), nil
}

func defaultRuntimeDir() (string, error) {
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		return filepath.Join(localAppData, "huddle", "run"), nil
	}
	return filepath.Join(os.TempDir(), "huddle", "run"), nil
}

func defaultRelayDir() (string, error) {
	return filepath.Join(os.TempDir(), "huddle", "relay"), nil
}

func ensureDir(dir string, perm os.FileMode) error {
	return os.MkdirAll(dir, perm)
}
