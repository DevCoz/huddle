package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultMCPPort = 47615

	envConfig  = "HUDDLE_CONFIG"
	envRuntime = "HUDDLE_RUNTIME"
	envMCPPort = "HUDDLE_MCP_PORT"
)

// ConfigDir returns the directory for persistent huddle configuration files
// (such as mcp-token). HUDDLE_CONFIG overrides the platform default.
func ConfigDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv(envConfig)); v != "" {
		return v, nil
	}
	return defaultConfigDir()
}

// RuntimeDir returns the directory for ephemeral daemon runtime files
// (huddle.sock, daemon.lock, daemon.log). HUDDLE_RUNTIME overrides the platform default.
func RuntimeDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv(envRuntime)); v != "" {
		return v, nil
	}
	return defaultRuntimeDir()
}

// EnsureConfigDir returns ConfigDir, creating it with mode 0700 if needed.
func EnsureConfigDir() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	if err := ensureDir(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// EnsureRuntimeDir returns RuntimeDir, creating it with mode 0700 if needed.
func EnsureRuntimeDir() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	if err := ensureDir(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// TokenPath returns the path to the MCP auth token file.
func TokenPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "mcp-token"), nil
}

// SocketPath returns the path to the daemon's local IPC unix socket.
func SocketPath() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "huddle.sock"), nil
}

// LockPath returns the path to the daemon's single-instance lock file.
func LockPath() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "daemon.lock"), nil
}

// LogPath returns the path to the daemon's log file.
func LogPath() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "daemon.log"), nil
}

// MCPPort returns the configured TCP port for the MCP HTTP server.
func MCPPort() (int, error) {
	raw := strings.TrimSpace(os.Getenv(envMCPPort))
	if raw == "" {
		return DefaultMCPPort, nil
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid %s=%q: must be an integer between 1 and 65535", envMCPPort, raw)
	}
	return port, nil
}
