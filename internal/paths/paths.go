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

	envConfig   = "HUDDLE_CONFIG"
	envRuntime  = "HUDDLE_RUNTIME"
	envRelay    = "HUDDLE_RELAY"
	envMCPPort  = "HUDDLE_MCP_PORT"
	envSkillDir = "HUDDLE_SKILL_DIR"
)

// ConfigDir returns the directory for persistent huddle configuration files
// (such as mcp-token, mains.json, agents.toml). HUDDLE_CONFIG overrides the platform default.
func ConfigDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv(envConfig)); v != "" {
		return v, nil
	}
	return defaultConfigDir()
}

// RuntimeDir returns the directory for ephemeral daemon runtime files
// (huddle.sock, daemon.lock, daemon.log, deliveries.json, questions/, turns/, results/).
// HUDDLE_RUNTIME overrides the platform default.
func RuntimeDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv(envRuntime)); v != "" {
		return v, nil
	}
	return defaultRuntimeDir()
}

// RelayDir returns the directory used for file-based IPC fallback by sandboxed agents.
// HUDDLE_RELAY overrides the platform default. By design this is NOT under XDG_RUNTIME_DIR
// on Unix, because agent sandboxes can write to /tmp.
func RelayDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv(envRelay)); v != "" {
		return v, nil
	}
	return defaultRelayDir()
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

// EnsureRelayDir returns RelayDir, creating it with mode 0700 if needed.
func EnsureRelayDir() (string, error) {
	dir, err := RelayDir()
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

// MainsPath returns the path to remembered main-agent charters (<config>/mains.json).
func MainsPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "mains.json"), nil
}

// UserAgentsTOML returns the user override path (<config>/agents.toml).
func UserAgentsTOML() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agents.toml"), nil
}

// SkillDir returns the huddle skill directory containing agents.toml.
// Checks HUDDLE_SKILL_DIR first, then relative to the running executable:
//   - <skill>/bin/<os>-<arch>/huddle -> <skill>
//   - <repo>/dist/bin/<os>-<arch>/huddle -> <repo>/huddle
//   - <skill>/bin/huddle -> <skill>
//   - ./huddle
func SkillDir() string {
	if v := strings.TrimSpace(os.Getenv(envSkillDir)); v != "" {
		return v
	}
	candidates := make([]string, 0, 8)
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Clean(filepath.Join(exeDir, "..", "..")),
			filepath.Clean(filepath.Join(exeDir, "..", "..", "..", "huddle")),
			filepath.Clean(filepath.Join(exeDir, "..")),
			exeDir,
		)
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "huddle"), wd)
	}
	for _, dir := range candidates {
		if info, err := os.Stat(filepath.Join(dir, "agents.toml")); err == nil && !info.IsDir() {
			return dir
		}
	}
	return ""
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

// DeliveriesPath returns the path to persisted pending deliveries.
func DeliveriesPath() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "deliveries.json"), nil
}

// QuestionsDir returns the directory holding persisted question records.
func QuestionsDir() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "questions"), nil
}

// TurnsDir returns the directory holding persisted subagent turn state files.
func TurnsDir() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "turns"), nil
}

// ResultsDir returns the directory holding persisted subagent turn outputs.
func ResultsDir() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "results"), nil
}

// OpsDir returns the directory holding persisted MCP message/start operation records.
func OpsDir() (string, error) {
	dir, err := RuntimeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "ops"), nil
}

// AgentKey returns the filename-safe form of an agent ID ("db/auth-fix" -> "db~auth-fix").
func AgentKey(agentID string) string {
	return strings.ReplaceAll(agentID, "/", "~")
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
