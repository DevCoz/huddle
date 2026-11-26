package setup

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	LaunchAgentLabel = "com.huddle.daemon"
	SystemdUnitName  = "huddle.service"
	WindowsTaskName  = "HuddleDaemon"
)

// ServiceStatus describes the current state of the OS daemon service.
type ServiceStatus struct {
	FilePath    string
	FileExists  bool
	FileMatches bool
	Loaded      bool
	Skipped     bool // true when HUDDLE_SERVICE=none
	Detail      string
}

// LaunchAgentPath returns the macOS LaunchAgent plist path under home.
func LaunchAgentPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", LaunchAgentLabel+".plist")
}

// SystemdUnitPath returns the Linux systemd user unit path under home/xdgConfig.
func SystemdUnitPath(home, xdgConfig string) string {
	cfg := strings.TrimSpace(xdgConfig)
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	return filepath.Join(cfg, "systemd", "user", SystemdUnitName)
}

// WindowsShimDir returns %LOCALAPPDATA%\huddle\bin (or fallback under home).
func WindowsShimDir(home, localAppData string) string {
	base := strings.TrimSpace(localAppData)
	if base == "" {
		base = filepath.Join(home, "AppData", "Local")
	}
	return filepath.Join(base, "huddle", "bin")
}

// RenderWindowsShim returns the contents of %LOCALAPPDATA%\huddle\bin\huddle.cmd.
func RenderWindowsShim(binaryPath string) string {
	return fmt.Sprintf("@echo off\r\n\"%s\" %%*\r\nexit /b %%ERRORLEVEL%%\r\n", binaryPath)
}

// ServicePathEnv returns a sensible PATH string for daemon service definitions.
func ServicePathEnv(env Env) string {
	localBin := filepath.Join(env.Home, ".local", "bin")
	kimiBin := filepath.Join(env.Home, ".kimi-code", "bin")
	switch env.GOOS {
	case "darwin":
		return strings.Join([]string{localBin, kimiBin, "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"}, ":")
	case "linux":
		return strings.Join([]string{localBin, kimiBin, "/usr/local/bin", "/usr/bin", "/bin"}, ":")
	default:
		return env.PATH
	}
}

// RenderLaunchAgentPlist renders the macOS LaunchAgent plist for `huddle daemon`.
func RenderLaunchAgentPlist(binaryPath, logPath, pathEnv string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>daemon</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>
  </dict>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, xmlEscape(LaunchAgentLabel), xmlEscape(binaryPath), xmlEscape(pathEnv), xmlEscape(logPath), xmlEscape(logPath))
}

// RenderSystemdUnit renders the Linux systemd user unit for `huddle daemon`.
func RenderSystemdUnit(binaryPath, pathEnv string) string {
	return fmt.Sprintf(`[Unit]
Description=huddle coding-agent daemon
After=default.target

[Service]
Type=simple
ExecStart=%s daemon
Restart=on-failure
RestartSec=2
Environment="PATH=%s"

[Install]
WantedBy=default.target
`, systemdQuote(binaryPath), strings.ReplaceAll(pathEnv, `"`, `\"`))
}

// WindowsTaskCreateArgs returns the schtasks.exe arguments to register HuddleDaemon at logon.
func WindowsTaskCreateArgs(binaryPath string) []string {
	return []string{
		"/Create", "/F",
		"/SC", "ONLOGON",
		"/TN", WindowsTaskName,
		"/TR", fmt.Sprintf(`"%s" daemon`, binaryPath),
	}
}

// WindowsTaskRunArgs returns the schtasks.exe arguments to start HuddleDaemon immediately.
func WindowsTaskRunArgs() []string {
	return []string{"/Run", "/TN", WindowsTaskName}
}

// WindowsTaskDeleteArgs returns the schtasks.exe arguments to delete HuddleDaemon.
func WindowsTaskDeleteArgs() []string {
	return []string{"/Delete", "/F", "/TN", WindowsTaskName}
}

// WindowsTaskQueryArgs returns the schtasks.exe arguments to check HuddleDaemon.
func WindowsTaskQueryArgs() []string {
	return []string{"/Query", "/TN", WindowsTaskName}
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"\\") {
		return s
	}
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func serviceLogPath(env Env) string {
	return filepath.Join(env.RuntimeDir, "daemon-service.log")
}

// ServiceFilePath returns the OS service file path (empty on Windows).
func ServiceFilePath(env Env) string {
	switch env.GOOS {
	case "darwin":
		return LaunchAgentPath(env.Home)
	case "linux":
		return SystemdUnitPath(env.Home, env.XDGConfigHome)
	default:
		return ""
	}
}

// ExpectedServiceText returns the rendered plist/unit content for Unix platforms.
func ExpectedServiceText(env Env, binaryPath string) string {
	pathEnv := ServicePathEnv(env)
	switch env.GOOS {
	case "darwin":
		return RenderLaunchAgentPlist(binaryPath, serviceLogPath(env), pathEnv)
	case "linux":
		return RenderSystemdUnit(binaryPath, pathEnv)
	default:
		return ""
	}
}

// CheckService inspects the OS service file and registration status.
func CheckService(env Env, binaryPath string) ServiceStatus {
	st := ServiceStatus{
		FilePath: ServiceFilePath(env),
		Skipped:  env.SkipServiceControl(),
	}
	switch env.GOOS {
	case "darwin":
		want := ExpectedServiceText(env, binaryPath)
		if raw, err := os.ReadFile(st.FilePath); err == nil {
			st.FileExists = true
			st.FileMatches = string(raw) == want
		}
		if st.Skipped {
			st.Detail = "HUDDLE_SERVICE=none (launchctl skipped)"
			return st
		}
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), LaunchAgentLabel)
		if err := exec.Command("launchctl", "print", target).Run(); err == nil {
			st.Loaded = true
			st.Detail = "loaded in launchd (" + target + ")"
		} else {
			st.Detail = "not loaded in launchd"
		}
	case "linux":
		want := ExpectedServiceText(env, binaryPath)
		if raw, err := os.ReadFile(st.FilePath); err == nil {
			st.FileExists = true
			st.FileMatches = string(raw) == want
		}
		if st.Skipped {
			st.Detail = "HUDDLE_SERVICE=none (systemctl skipped)"
			return st
		}
		if out, err := exec.Command("systemctl", "--user", "is-enabled", SystemdUnitName).CombinedOutput(); err == nil && strings.Contains(string(out), "enabled") {
			st.Loaded = true
			st.Detail = "enabled in systemd --user"
		} else {
			st.Detail = "not enabled in systemd --user"
		}
	case "windows":
		if st.Skipped {
			st.Detail = "HUDDLE_SERVICE=none (schtasks skipped)"
			return st
		}
		if err := exec.Command("schtasks", WindowsTaskQueryArgs()...).Run(); err == nil {
			st.Loaded = true
			st.FileExists = true
			st.FileMatches = true
			st.Detail = "scheduled task " + WindowsTaskName + " registered"
		} else {
			st.Detail = "scheduled task " + WindowsTaskName + " not registered"
		}
	}
	return st
}

// InstallService writes the service definition file (plist/unit on macOS/Linux)
// and registers/starts it unless HUDDLE_SERVICE=none.
func InstallService(env Env, binaryPath string) (string, error) {
	switch env.GOOS {
	case "darwin":
		plistPath := LaunchAgentPath(env.Home)
		if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
			return "", fmt.Errorf("create LaunchAgents dir: %w", err)
		}
		content := ExpectedServiceText(env, binaryPath)
		if err := os.WriteFile(plistPath, []byte(content), 0o644); err != nil {
			return "", fmt.Errorf("write %s: %w", plistPath, err)
		}
		if env.SkipServiceControl() {
			return "wrote plist only (HUDDLE_SERVICE=none; skipped launchctl load)", nil
		}
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		target := domain + "/" + LaunchAgentLabel
		_ = exec.Command("launchctl", "bootout", target).Run()
		if out, err := exec.Command("launchctl", "bootstrap", domain, plistPath).CombinedOutput(); err != nil {
			return "", fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
		}
		_ = exec.Command("launchctl", "kickstart", "-k", target).Run()
		return "", nil
	case "linux":
		unitPath := SystemdUnitPath(env.Home, env.XDGConfigHome)
		if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
			return "", fmt.Errorf("create systemd user dir: %w", err)
		}
		content := ExpectedServiceText(env, binaryPath)
		if err := os.WriteFile(unitPath, []byte(content), 0o644); err != nil {
			return "", fmt.Errorf("write %s: %w", unitPath, err)
		}
		if env.SkipServiceControl() {
			return "wrote systemd unit only (HUDDLE_SERVICE=none; skipped systemctl)", nil
		}
		if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
			return fmt.Sprintf("wrote unit; systemctl --user daemon-reload failed (%s)", strings.TrimSpace(string(out))), nil
		}
		if out, err := exec.Command("systemctl", "--user", "enable", "--now", SystemdUnitName).CombinedOutput(); err != nil {
			return fmt.Sprintf("wrote unit; systemctl --user enable --now failed (%s)", strings.TrimSpace(string(out))), nil
		}
		return "", nil
	case "windows":
		if env.SkipServiceControl() {
			return "skipped scheduled task registration (HUDDLE_SERVICE=none)", nil
		}
		if out, err := exec.Command("schtasks", WindowsTaskCreateArgs(binaryPath)...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("schtasks create: %v: %s", err, strings.TrimSpace(string(out)))
		}
		_ = exec.Command("schtasks", WindowsTaskRunArgs()...).Run()
		return "", nil
	default:
		return "unsupported OS for background service", nil
	}
}

// UninstallService stops/unloads the OS service (unless HUDDLE_SERVICE=none)
// and deletes its plist/unit file.
func UninstallService(env Env) (string, error) {
	switch env.GOOS {
	case "darwin":
		plistPath := LaunchAgentPath(env.Home)
		if !env.SkipServiceControl() {
			target := fmt.Sprintf("gui/%d/%s", os.Getuid(), LaunchAgentLabel)
			_ = exec.Command("launchctl", "bootout", target).Run()
		}
		if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		return "", nil
	case "linux":
		unitPath := SystemdUnitPath(env.Home, env.XDGConfigHome)
		if !env.SkipServiceControl() {
			_ = exec.Command("systemctl", "--user", "disable", "--now", SystemdUnitName).Run()
		}
		if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if !env.SkipServiceControl() {
			_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		}
		return "", nil
	case "windows":
		if env.SkipServiceControl() {
			return "skipped scheduled task removal (HUDDLE_SERVICE=none)", nil
		}
		_ = exec.Command("schtasks", "/End", "/TN", WindowsTaskName).Run()
		_ = exec.Command("schtasks", WindowsTaskDeleteArgs()...).Run()
		return "", nil
	default:
		return "", nil
	}
}
