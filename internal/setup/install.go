package setup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
	"github.com/DevriesL/huddle/internal/config"
	"github.com/DevriesL/huddle/internal/ipc"
	"github.com/DevriesL/huddle/internal/mcpserver"
	"github.com/DevriesL/huddle/internal/paths"
	"github.com/DevriesL/huddle/internal/version"
)

const (
	ClaudeRule = "Bash(huddle:*)"
	AgyRule    = "command(huddle)"
)

var herdrIntegrations = map[string]string{
	"claude": "claude",
	"codex":  "codex",
	"kimi":   "kimi",
	"grok":   "grok",
	"agy":    "antigravity-cli",
}

// Env captures all environment-derived paths and platform parameters so every
// install/uninstall/doctor step is isolated under HOME and testable cross-platform.
type Env struct {
	Home           string
	GOOS           string
	GOARCH         string
	LocalAppData   string
	AppData        string
	XDGConfigHome  string
	ConfigDir      string
	RuntimeDir     string
	RelayDir       string
	MCPPort        int
	PATH           string
	ServiceMode    string // "none" skips launchctl/systemctl/schtasks
	SkillSource    string
	Version        string
	IsolateApps    bool // when true (tests), ignore /Applications system-wide checks
	CustomFindCLI  func(kind string) string
	CustomFindHC   func() (string, error)
	CustomFindHerdr func() (string, error)
}

// DefaultEnv constructs Env from the live process environment.
func DefaultEnv() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, fmt.Errorf("resolve home dir: %w", err)
	}
	cfgDir, err := paths.ConfigDir()
	if err != nil {
		return Env{}, err
	}
	rtDir, err := paths.RuntimeDir()
	if err != nil {
		return Env{}, err
	}
	relayDir, err := paths.RelayDir()
	if err != nil {
		return Env{}, err
	}
	port, err := paths.MCPPort()
	if err != nil {
		return Env{}, err
	}
	return Env{
		Home:          home,
		GOOS:          runtime.GOOS,
		GOARCH:        runtime.GOARCH,
		LocalAppData:  os.Getenv("LOCALAPPDATA"),
		AppData:       os.Getenv("APPDATA"),
		XDGConfigHome: os.Getenv("XDG_CONFIG_HOME"),
		ConfigDir:     cfgDir,
		RuntimeDir:    rtDir,
		RelayDir:      relayDir,
		MCPPort:       port,
		PATH:          os.Getenv("PATH"),
		ServiceMode:   strings.TrimSpace(strings.ToLower(os.Getenv("HUDDLE_SERVICE"))),
		SkillSource:   paths.SkillDir(),
		Version:       version.Version,
	}, nil
}

// SkipServiceControl reports whether OS service manager invocations are disabled.
func (e Env) SkipServiceControl() bool {
	return e.ServiceMode == "none"
}

func (e Env) SkillHome() string {
	return filepath.Join(e.Home, ".agents", "skills", "huddle")
}

func (e Env) LocalBinLink() string {
	if e.GOOS == "windows" {
		return filepath.Join(WindowsShimDir(e.Home, e.LocalAppData), "huddle.cmd")
	}
	return filepath.Join(e.Home, ".local", "bin", "huddle")
}

func (e Env) ClaudeSkillPath() string {
	return filepath.Join(e.Home, ".claude", "skills", "huddle")
}

func (e Env) AgySkillPath() string {
	return filepath.Join(e.Home, ".gemini", "config", "skills", "huddle")
}

func (e Env) ClaudeSettingsPath() string {
	return filepath.Join(e.Home, ".claude", "settings.json")
}

func (e Env) AgySettingsPath() string {
	return filepath.Join(e.Home, ".gemini", "antigravity-cli", "settings.json")
}

func (e Env) CodexConfigPath() string {
	return filepath.Join(e.Home, ".codex", "config.toml")
}

func (e Env) ClaudeDesktopConfigPath() string {
	switch e.GOOS {
	case "darwin":
		return filepath.Join(e.Home, "Library", "Application Support", "Claude", "claude_desktop_config.json")
	case "windows":
		base := strings.TrimSpace(e.AppData)
		if base == "" {
			base = filepath.Join(e.Home, "AppData", "Roaming")
		}
		return filepath.Join(base, "Claude", "claude_desktop_config.json")
	default:
		base := strings.TrimSpace(e.XDGConfigHome)
		if base == "" {
			base = filepath.Join(e.Home, ".config")
		}
		return filepath.Join(base, "Claude", "claude_desktop_config.json")
	}
}

func (e Env) TokenPath() string {
	return filepath.Join(e.ConfigDir, "mcp-token")
}

// PlatformBinaryIn returns the platform-specific binary inside a skill folder.
func PlatformBinaryIn(skillDir, goos, goarch string) string {
	name := "huddle"
	if goos == "windows" {
		name = "huddle.exe"
	}
	return filepath.Join(skillDir, "bin", fmt.Sprintf("%s-%s", goos, goarch), name)
}

// TargetBinary returns the platform binary path inside SkillHome (falling back
// to SkillHome/bin/huddle only if the platform binary does not exist in source).
func (e Env) TargetBinary() string {
	plat := PlatformBinaryIn(e.SkillHome(), e.GOOS, e.GOARCH)
	if fileExists(plat) {
		return plat
	}
	if e.SkillSource != "" && fileExists(PlatformBinaryIn(e.SkillSource, e.GOOS, e.GOARCH)) {
		return plat
	}
	if e.GOOS == "windows" {
		return plat
	}
	return filepath.Join(e.SkillHome(), "bin", "huddle")
}

func (e Env) findCLI(kind string) string {
	if e.CustomFindCLI != nil {
		return e.CustomFindCLI(kind)
	}
	return config.FindCLI(kind)
}

func (e Env) cliInstalled(kind string) bool {
	return e.findCLI(kind) != ""
}

func (e Env) findHC() (string, error) {
	if e.CustomFindHC != nil {
		return e.CustomFindHC()
	}
	return backend.FindHC()
}

func (e Env) findHerdr() (string, error) {
	if e.CustomFindHerdr != nil {
		return e.CustomFindHerdr()
	}
	if e.GOOS == "windows" {
		return "", errors.New("herdr is not available on Windows")
	}
	return backend.FindHerdr()
}

// ChatGPTDesktopInstalled reports whether ChatGPT desktop is installed.
func (e Env) ChatGPTDesktopInstalled() bool {
	switch e.GOOS {
	case "darwin":
		if dirExists(filepath.Join(e.Home, "Applications", "ChatGPT.app")) ||
			dirExists(filepath.Join(e.Home, "Library", "Application Support", "com.openai.chat")) {
			return true
		}
		if !e.IsolateApps && dirExists("/Applications/ChatGPT.app") {
			return true
		}
		return false
	case "windows":
		local := strings.TrimSpace(e.LocalAppData)
		if local == "" {
			local = filepath.Join(e.Home, "AppData", "Local")
		}
		if dirExists(filepath.Join(local, "Programs", "ChatGPT")) {
			return true
		}
		if matches, _ := filepath.Glob(filepath.Join(local, "Packages", "OpenAI.ChatGPT*")); len(matches) > 0 {
			return true
		}
		return false
	default:
		if fileExists(filepath.Join(e.Home, ".local", "share", "applications", "chatgpt.desktop")) {
			return true
		}
		if !e.IsolateApps && fileExists("/usr/share/applications/chatgpt.desktop") {
			return true
		}
		return false
	}
}

// ClaudeDesktopInstalled reports whether Claude Desktop is installed.
func (e Env) ClaudeDesktopInstalled() bool {
	if dirExists(filepath.Dir(e.ClaudeDesktopConfigPath())) {
		return true
	}
	switch e.GOOS {
	case "darwin":
		if dirExists(filepath.Join(e.Home, "Applications", "Claude.app")) {
			return true
		}
		if !e.IsolateApps && dirExists("/Applications/Claude.app") {
			return true
		}
		return false
	case "windows":
		local := strings.TrimSpace(e.LocalAppData)
		if local == "" {
			local = filepath.Join(e.Home, "AppData", "Local")
		}
		return dirExists(filepath.Join(local, "AnthropicClaude"))
	default:
		if fileExists(filepath.Join(e.Home, ".local", "share", "applications", "claude.desktop")) {
			return true
		}
		return !e.IsolateApps && fileExists("/usr/share/applications/claude.desktop")
	}
}

// Step represents a single planned install or uninstall action.
type Step struct {
	Description string
	Action      func() (string, error) // optional non-empty string = skipped note
}

// PlanResult holds the planned steps and any non-applicable explanations.
type PlanResult struct {
	Steps         []Step
	NotApplicable []string
}

// --- version & tree helpers ---

var (
	pluginVersionRE = regexp.MustCompile(`(?m)^version\s*=\s*"([^"]+)"`)
	pyVersionRE     = regexp.MustCompile(`__version__\s*=\s*"([^"]+)"`)
	numPartRE       = regexp.MustCompile(`\d+`)
)

// VersionOf reads the huddle version stored in a skill folder (2.0 herdr-plugin.toml,
// falling back to 1.x lib/huddle/__init__.py for smooth upgrades).
func VersionOf(folder string) string {
	if raw, err := os.ReadFile(filepath.Join(folder, "herdr-plugin.toml")); err == nil {
		if m := pluginVersionRE.FindSubmatch(raw); len(m) > 1 {
			return string(m[1])
		}
	}
	if raw, err := os.ReadFile(filepath.Join(folder, "lib", "huddle", "__init__.py")); err == nil {
		if m := pyVersionRE.FindSubmatch(raw); len(m) > 1 {
			return string(m[1])
		}
	}
	return ""
}

// VersionNewer reports whether version a is strictly newer than b.
func VersionNewer(a, b string) bool {
	pa := versionParts(a)
	pb := versionParts(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va != vb {
			return va > vb
		}
	}
	return false
}

func versionParts(v string) []int {
	raw := numPartRE.FindAllString(v, -1)
	if len(raw) == 0 {
		return []int{0}
	}
	out := make([]int, len(raw))
	for i, s := range raw {
		n, _ := strconv.Atoi(s)
		out[i] = n
	}
	return out
}

func samePlace(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}

func ignoreTreeEntry(name string) bool {
	return name == "__pycache__" || name == ".git" || name == ".DS_Store" || strings.HasSuffix(name, ".pyc")
}

// SameTree reports whether directories a and b contain identical non-cache files.
func SameTree(a, b string) bool {
	fa, errA := collectTree(a)
	fb, errB := collectTree(b)
	if errA != nil || errB != nil || len(fa) != len(fb) {
		return false
	}
	for rel, dataA := range fa {
		dataB, ok := fb[rel]
		if !ok || !bytes.Equal(dataA, dataB) {
			return false
		}
	}
	return true
}

func collectTree(root string) (map[string][]byte, error) {
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, errors.New("not a dir")
	}
	out := make(map[string][]byte)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		if ignoreTreeEntry(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = data
		return nil
	})
	return out, err
}

// CopyTree atomically replaces dst with a copy of src (skipping caches).
func CopyTree(src, dst string) error {
	staging := dst + ".installing"
	replaced := dst + ".replaced"
	_ = os.RemoveAll(staging)
	_ = os.RemoveAll(replaced)

	if err := copyDirRecursive(src, staging); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	if fi, err := os.Lstat(dst); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			_ = os.Remove(dst)
		} else {
			if err := os.Rename(dst, replaced); err != nil {
				_ = os.RemoveAll(staging)
				return err
			}
		}
	}
	if err := os.Rename(staging, dst); err != nil {
		if _, statErr := os.Stat(replaced); statErr == nil {
			_ = os.Rename(replaced, dst)
		}
		_ = os.RemoveAll(staging)
		return err
	}
	_ = os.RemoveAll(replaced)
	return nil
}

func copyDirRecursive(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel != "." && ignoreTreeEntry(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := dst
		if rel != "." {
			target = filepath.Join(dst, rel)
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		return os.WriteFile(target, data, mode)
	})
}

func createSymlink(target, at string) error {
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(at); err == nil {
		if err := os.Remove(at); err != nil {
			return err
		}
	}
	return os.Symlink(target, at)
}

func isSymlink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func copyFile(src, dst string, mode os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, mode)
}

func backupFile(path string) error {
	if !fileExists(path) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".bak-huddle", data, 0o600)
}

// --- JSON & permission rule helpers ---

func readJSONMap(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func writeJSONMap(path string, m map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}

// RulePresent checks whether rule is in permissions.allow of a JSON settings file.
func RulePresent(path, rule string) bool {
	m := readJSONMap(path)
	perms, _ := m["permissions"].(map[string]any)
	allow, _ := perms["allow"].([]any)
	for _, item := range allow {
		if s, ok := item.(string); ok && s == rule {
			return true
		}
	}
	return false
}

// AddRule adds rule to permissions.allow in path (writing .bak-huddle first).
func AddRule(path, rule string) error {
	if err := backupFile(path); err != nil {
		return err
	}
	m := readJSONMap(path)
	perms, ok := m["permissions"].(map[string]any)
	if !ok || perms == nil {
		perms = map[string]any{}
		m["permissions"] = perms
	}
	allow, _ := perms["allow"].([]any)
	for _, item := range allow {
		if s, ok := item.(string); ok && s == rule {
			return nil
		}
	}
	perms["allow"] = append(allow, rule)
	return writeJSONMap(path, m)
}

// RemoveRule removes rule from permissions.allow in path (writing .bak-huddle first).
func RemoveRule(path, rule string) error {
	if !RulePresent(path, rule) {
		return nil
	}
	if err := backupFile(path); err != nil {
		return err
	}
	m := readJSONMap(path)
	perms, _ := m["permissions"].(map[string]any)
	allow, _ := perms["allow"].([]any)
	kept := make([]any, 0, len(allow))
	for _, item := range allow {
		if s, ok := item.(string); ok && s == rule {
			continue
		}
		kept = append(kept, item)
	}
	perms["allow"] = kept
	return writeJSONMap(path, m)
}

// --- Desktop app MCP helpers ---

// DesiredMCPURL returns the MCP URL with the auth token in the path.
// If readOnly is true and the token file does not exist yet, returns a placeholder URL.
func (e Env) DesiredMCPURL(readOnly bool) (string, bool, error) {
	tokPath := e.TokenPath()
	raw, err := os.ReadFile(tokPath)
	if err == nil {
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			return fmt.Sprintf("http://127.0.0.1:%d/mcp/%s", e.MCPPort, tok), true, nil
		}
	}
	if readOnly {
		return fmt.Sprintf("http://127.0.0.1:%d/mcp/<token>", e.MCPPort), false, nil
	}
	tok, err := mcpserver.LoadOrCreateToken(tokPath)
	if err != nil {
		return "", false, err
	}
	return fmt.Sprintf("http://127.0.0.1:%d/mcp/%s", e.MCPPort, tok), true, nil
}

// CodexMCPURL reads [mcp_servers.huddle].url from ~/.codex/config.toml.
func CodexMCPURL(codexConfigPath string) string {
	raw, err := os.ReadFile(codexConfigPath)
	if err != nil {
		return ""
	}
	tbl, ok, err := ReadTOMLTable(string(raw), "mcp_servers.huddle")
	if err != nil || !ok {
		return ""
	}
	u, _ := tbl["url"].(string)
	return strings.TrimSpace(u)
}

// SetCodexMCPURL writes [mcp_servers.huddle] url = "..." into codexConfigPath.
func SetCodexMCPURL(codexConfigPath, mcpURL string) error {
	var text string
	if fileExists(codexConfigPath) {
		if err := backupFile(codexConfigPath); err != nil {
			return err
		}
		raw, err := os.ReadFile(codexConfigPath)
		if err != nil {
			return err
		}
		text = string(raw)
	}
	updated := SetTOMLKey(text, "mcp_servers.huddle", "url", FormatTOMLString(mcpURL))
	if err := os.MkdirAll(filepath.Dir(codexConfigPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(codexConfigPath, []byte(updated), 0o644)
}

// RemoveCodexMCPServer removes [mcp_servers.huddle] from codexConfigPath.
func RemoveCodexMCPServer(codexConfigPath string) error {
	raw, err := os.ReadFile(codexConfigPath)
	if err != nil {
		return nil
	}
	updated, removed := RemoveTOMLTable(string(raw), "mcp_servers.huddle")
	if !removed {
		return nil
	}
	if err := backupFile(codexConfigPath); err != nil {
		return err
	}
	return os.WriteFile(codexConfigPath, []byte(updated), 0o644)
}

// ClaudeDesktopMCPConfig reads mcpServers.huddle from claude_desktop_config.json.
func ClaudeDesktopMCPConfig(path string) (command string, args []string, present bool) {
	m := readJSONMap(path)
	servers, ok := m["mcpServers"].(map[string]any)
	if !ok {
		return "", nil, false
	}
	entry, ok := servers["huddle"].(map[string]any)
	if !ok {
		return "", nil, false
	}
	cmd, _ := entry["command"].(string)
	rawArgs, _ := entry["args"].([]any)
	outArgs := make([]string, 0, len(rawArgs))
	for _, a := range rawArgs {
		if s, ok := a.(string); ok {
			outArgs = append(outArgs, s)
		}
	}
	return cmd, outArgs, true
}

// SetClaudeDesktopMCP writes mcpServers.huddle = {command, args: ["mcp"]} preserving all other servers.
func SetClaudeDesktopMCP(path, binaryPath string) error {
	if err := backupFile(path); err != nil {
		return err
	}
	m := readJSONMap(path)
	servers, ok := m["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = map[string]any{}
		m["mcpServers"] = servers
	}
	servers["huddle"] = map[string]any{
		"command": binaryPath,
		"args":    []string{"mcp"},
	}
	return writeJSONMap(path, m)
}

// RemoveClaudeDesktopMCP removes mcpServers.huddle preserving all other servers.
func RemoveClaudeDesktopMCP(path string) error {
	_, _, present := ClaudeDesktopMCPConfig(path)
	if !present {
		return nil
	}
	if err := backupFile(path); err != nil {
		return err
	}
	m := readJSONMap(path)
	servers, ok := m["mcpServers"].(map[string]any)
	if !ok {
		return nil
	}
	delete(servers, "huddle")
	return writeJSONMap(path, m)
}

// --- Codex background daemon helpers ---

// CodexDaemonOn reports whether Codex's shared background server is enabled (default true).
func (e Env) CodexDaemonOn() bool {
	if !e.cliInstalled("codex") {
		return false
	}
	raw, err := os.ReadFile(e.CodexConfigPath())
	if err != nil {
		return true
	}
	tbl, ok, err := ReadTOMLTable(string(raw), "features")
	if err != nil {
		return false // unreadable config left alone
	}
	if !ok {
		return true
	}
	v, exists := tbl["daemon_auto_start"]
	if !exists {
		return true
	}
	b, ok := v.(bool)
	return !ok || b
}

// CodexDaemonOff sets features.daemon_auto_start = false in ~/.codex/config.toml.
func (e Env) CodexDaemonOff() error {
	cfgPath := e.CodexConfigPath()
	var text string
	if fileExists(cfgPath) {
		if err := backupFile(cfgPath); err != nil {
			return err
		}
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			return err
		}
		text = string(raw)
	}
	updated := SetTOMLKey(text, "features", "daemon_auto_start", "false")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(cfgPath, []byte(updated), 0o644); err != nil {
		return err
	}
	if e.CodexDaemonOn() {
		return fmt.Errorf("could not set features.daemon_auto_start in %s; set it to false by hand", cfgPath)
	}
	return nil
}

// CodexDaemonRunning reports whether codex's shared background daemon is running.
func (e Env) CodexDaemonRunning() bool {
	if e.SkipServiceControl() || !e.cliInstalled("codex") {
		return false
	}
	codexBin := e.findCLI("codex")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, codexBin, "app-server", "daemon", "version")
	cmd.Env = e.subprocEnv()
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	var payload struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(out, &payload) != nil {
		return false
	}
	return payload.Status == "running"
}

func (e Env) subprocEnv() []string {
	out := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "HOME="+e.Home)
	if e.XDGConfigHome != "" {
		out = append(out, "XDG_CONFIG_HOME="+e.XDGConfigHome)
	} else {
		out = append(out, "XDG_CONFIG_HOME="+filepath.Join(e.Home, ".config"))
	}
	return out
}

// --- herdr helpers (only when herdr is installed) ---

func (e Env) missingHerdrIntegrations(herdrBin string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, herdrBin, "integration", "status")
	cmd.Env = e.subprocEnv()
	out, err := cmd.Output()
	current := make(map[string]bool)
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, ": current") {
				name, _, _ := strings.Cut(line, ":")
				current[strings.TrimSpace(name)] = true
			}
		}
	}
	var missing []string
	for _, kind := range config.Kinds {
		name := herdrIntegrations[kind]
		if e.cliInstalled(kind) && !current[name] {
			missing = append(missing, kind)
		}
	}
	return missing
}

func (e Env) installHerdrIntegration(herdrBin, kind string) (string, error) {
	name := herdrIntegrations[kind]
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, herdrBin, "integration", "install", name)
	cmd.Env = e.subprocEnv()
	out, err := cmd.CombinedOutput()
	if err == nil {
		return "", nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	reason := err.Error()
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
		reason = strings.TrimSpace(lines[len(lines)-1])
	}
	return fmt.Sprintf("herdr could not: %s. Start %s once, then run huddle install again.", reason, kind), nil
}

func (e Env) herdrPluginPath(herdrBin string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, herdrBin, "plugin", "list", "--json")
	cmd.Env = e.subprocEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	var resp struct {
		Result struct {
			Plugins []struct {
				PluginID   string `json:"plugin_id"`
				PluginRoot string `json:"plugin_root"`
				Enabled    *bool  `json:"enabled"`
			} `json:"plugins"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &resp) != nil {
		return "", false
	}
	for _, p := range resp.Result.Plugins {
		if p.PluginID == "huddle" && (p.Enabled == nil || *p.Enabled) {
			return p.PluginRoot, true
		}
	}
	return "", false
}

func (e Env) herdrPluginLinked(herdrBin string) bool {
	root, ok := e.herdrPluginPath(herdrBin)
	if !ok {
		return false
	}
	return root == "" || samePlace(root, e.SkillHome())
}

func (e Env) relinkHerdrPlugin(herdrBin string) error {
	if _, ok := e.herdrPluginPath(herdrBin); ok {
		cmd := exec.Command(herdrBin, "plugin", "unlink", "huddle")
		cmd.Env = e.subprocEnv()
		_ = cmd.Run()
	}
	cmd := exec.Command(herdrBin, "plugin", "link", e.SkillHome())
	cmd.Env = e.subprocEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("herdr plugin link: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (e Env) unlinkHerdrPlugin(herdrBin string) (string, error) {
	cmd := exec.Command(herdrBin, "plugin", "unlink", "huddle")
	cmd.Env = e.subprocEnv()
	out, err := cmd.CombinedOutput()
	if err == nil {
		return "", nil
	}
	msg := strings.TrimSpace(string(out))
	if strings.Contains(msg, "server_not_running") {
		return "herdr is not running. Start herdr, then run: herdr plugin unlink huddle", nil
	}
	return fmt.Sprintf("herdr could not: %s", msg), nil
}

// --- Skill copy helpers ---

type skillTarget struct {
	Path string
	How  string // "link" or "copy"
	CLI  string
}

func (e Env) skillCopies() []skillTarget {
	var out []skillTarget
	if e.cliInstalled("claude") || dirExists(filepath.Dir(e.ClaudeSkillPath())) {
		how := "link"
		if e.GOOS == "windows" {
			how = "copy"
		}
		out = append(out, skillTarget{Path: e.ClaudeSkillPath(), How: how, CLI: "Claude Code"})
	}
	if e.cliInstalled("agy") || dirExists(filepath.Dir(e.AgySkillPath())) {
		out = append(out, skillTarget{Path: e.AgySkillPath(), How: "copy", CLI: "agy"})
	}
	return out
}

func (e Env) claudeCopyOwnedElsewhere() bool {
	p := e.ClaudeSkillPath()
	return dirExists(p) && !isSymlink(p) && e.GOOS != "windows"
}

// OtherNewerCopy returns the path of an installed skill copy strictly newer than source.
func (e Env) OtherNewerCopy(source string) string {
	mine := VersionOf(source)
	if mine == "" {
		mine = e.Version
	}
	candidates := []string{e.SkillHome()}
	for _, sc := range e.skillCopies() {
		candidates = append(candidates, sc.Path)
	}
	for _, p := range candidates {
		if dirExists(p) && !samePlace(p, source) && VersionNewer(VersionOf(p), mine) {
			return p
		}
	}
	return ""
}

// --- Windows user PATH helpers ---

func pathContainsDir(pathEnv, dir string) bool {
	cleanDir := filepath.Clean(dir)
	for _, p := range filepath.SplitList(pathEnv) {
		if strings.TrimSpace(p) == "" {
			continue
		}
		cp := filepath.Clean(p)
		if runtime.GOOS == "windows" {
			if strings.EqualFold(cp, cleanDir) {
				return true
			}
		} else if cp == cleanDir {
			return true
		}
	}
	return false
}

// WindowsAddUserPATHCommand returns the PowerShell script that adds dir to HKCU Environment Path.
func WindowsAddUserPATHCommand(dir string) string {
	return fmt.Sprintf(`$d=%s; $p=[Environment]::GetEnvironmentVariable('Path','User'); $parts=@(); if ($p) { $parts=$p -split ';' | Where-Object { $_ -ne '' } }; if (-not ($parts | Where-Object { $_.TrimEnd('\') -ieq $d.TrimEnd('\') })) { [Environment]::SetEnvironmentVariable('Path', (($parts + $d) -join ';'), 'User') }`, strconv.Quote(dir))
}

// WindowsRemoveUserPATHCommand returns the PowerShell script that removes dir from HKCU Environment Path.
func WindowsRemoveUserPATHCommand(dir string) string {
	return fmt.Sprintf(`$d=%s; $p=[Environment]::GetEnvironmentVariable('Path','User'); if ($p) { $parts=$p -split ';' | Where-Object { $_ -ne '' -and $_.TrimEnd('\') -ine $d.TrimEnd('\') }; [Environment]::SetEnvironmentVariable('Path', ($parts -join ';'), 'User') }`, strconv.Quote(dir))
}

// --- Install planning & execution ---

// PlanInstall builds the ordered list of install steps plus any non-applicable notes.
func PlanInstall(env Env) PlanResult {
	var res PlanResult
	source := env.SkillSource
	home := env.SkillHome()

	// 1. Skill home copy (~/.agents/skills/huddle)
	if source != "" && !samePlace(source, home) && !SameTree(source, home) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("copy this skill folder (%s) to %s, the installed copy: Codex, Kimi and Grok read skills there", source, home),
			Action: func() (string, error) {
				return "", CopyTree(source, home)
			},
		})
	}

	// 2. Per-CLI skill copies or links
	claudeFound := false
	agyFound := false
	for _, sc := range env.skillCopies() {
		if sc.CLI == "Claude Code" {
			claudeFound = true
		}
		if sc.CLI == "agy" {
			agyFound = true
		}
		if samePlace(sc.Path, home) || (source != "" && samePlace(sc.Path, source)) {
			continue
		}
		scCopy := sc
		if sc.How == "link" {
			if env.claudeCopyOwnedElsewhere() {
				res.NotApplicable = append(res.NotApplicable, fmt.Sprintf("Claude Code skill (%s): owned by another skill installer, leaving untouched", sc.Path))
				continue
			}
			if !(isSymlink(sc.Path) && samePlace(sc.Path, home)) {
				res.Steps = append(res.Steps, Step{
					Description: fmt.Sprintf("link %s -> %s, so %s reads the skill", sc.Path, home, sc.CLI),
					Action: func() (string, error) {
						return "", createSymlink(home, scCopy.Path)
					},
				})
			}
		} else {
			ref := source
			if ref == "" {
				ref = home
			}
			if !SameTree(ref, sc.Path) {
				res.Steps = append(res.Steps, Step{
					Description: fmt.Sprintf("copy the skill to %s for %s", sc.Path, sc.CLI),
					Action: func() (string, error) {
						return "", CopyTree(home, scCopy.Path)
					},
				})
			}
		}
	}
	if !claudeFound {
		res.NotApplicable = append(res.NotApplicable, "Claude Code skill link & allow rule: claude is not installed")
	}
	if !agyFound {
		res.NotApplicable = append(res.NotApplicable, "agy skill copy & allow rule: agy is not installed")
	}

	// 3. PATH binary link (macOS/Linux) or Windows shim + HKCU Path
	targetBin := env.TargetBinary()
	if env.GOOS == "windows" {
		shimDir := WindowsShimDir(env.Home, env.LocalAppData)
		shimPath := filepath.Join(shimDir, "huddle.cmd")
		wantShim := RenderWindowsShim(targetBin)
		existing, _ := os.ReadFile(shimPath)
		if string(existing) != wantShim {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("write Windows shim %s -> %s", shimPath, targetBin),
				Action: func() (string, error) {
					if err := os.MkdirAll(shimDir, 0o755); err != nil {
						return "", err
					}
					return "", os.WriteFile(shimPath, []byte(wantShim), 0o644)
				},
			})
		}
		if !pathContainsDir(env.PATH, shimDir) {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("add %s to your Windows user PATH (HKCU\\Environment)", shimDir),
				Action: func() (string, error) {
					if env.SkipServiceControl() {
						return "skipped Windows user PATH edit (HUDDLE_SERVICE=none)", nil
					}
					cmd := exec.Command("powershell", "-NoProfile", "-Command", WindowsAddUserPATHCommand(shimDir))
					if out, err := cmd.CombinedOutput(); err != nil {
						return "", fmt.Errorf("update Windows user PATH: %v: %s", err, strings.TrimSpace(string(out)))
					}
					return "", nil
				},
			})
		}
	} else {
		linkPath := env.LocalBinLink()
		if !(isSymlink(linkPath) && samePlace(linkPath, targetBin)) {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("link %s -> %s, so every agent can run huddle", linkPath, targetBin),
				Action: func() (string, error) {
					return "", createSymlink(targetBin, linkPath)
				},
			})
		}
	}

	// 4. Default agents.toml in config dir
	userCfg := filepath.Join(env.ConfigDir, "agents.toml")
	srcCfg := filepath.Join(source, "agents.toml")
	if !fileExists(userCfg) && source != "" && fileExists(srcCfg) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("write the default subagent profiles to %s (edit them there)", userCfg),
			Action: func() (string, error) {
				if err := os.MkdirAll(env.ConfigDir, 0o700); err != nil {
					return "", err
				}
				return "", copyFile(srcCfg, userCfg, 0o644)
			},
		})
	}

	// 5. herdr (only when herdr is installed)
	if herdrBin, err := env.findHerdr(); err == nil && herdrBin != "" {
		for _, kind := range env.missingHerdrIntegrations(herdrBin) {
			k := kind
			name := herdrIntegrations[k]
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("install herdr's %s integration (herdr integration install %s): it tells herdr which conversation %s runs in each pane", name, name, k),
				Action: func() (string, error) {
					return env.installHerdrIntegration(herdrBin, k)
				},
			})
		}
		if !env.herdrPluginLinked(herdrBin) {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("link %s as a herdr plugin (herdr plugin link): herdr notifies huddle when agents start or close", home),
				Action: func() (string, error) {
					return "", env.relinkHerdrPlugin(herdrBin)
				},
			})
		}
	} else {
		res.NotApplicable = append(res.NotApplicable, "herdr integrations & plugin link: herdr is not installed")
	}

	// 6. Codex background server off
	if env.cliInstalled("codex") {
		if env.CodexDaemonOn() {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("set features.daemon_auto_start = false in %s (a backup is written first): by default Codex runs sessions in a shared background server, whose commands cannot see the agent terminal", env.CodexConfigPath()),
				Action: func() (string, error) {
					return "", env.CodexDaemonOff()
				},
			})
		}
		if env.CodexDaemonRunning() {
			codexBin := env.findCLI("codex")
			res.Steps = append(res.Steps, Step{
				Description: "stop Codex's running background server (codex app-server daemon stop): while it runs, new Codex windows attach to it even with daemon_auto_start off",
				Action: func() (string, error) {
					cmd := exec.Command(codexBin, "app-server", "daemon", "stop")
					cmd.Env = env.subprocEnv()
					if out, err := cmd.CombinedOutput(); err != nil {
						return "", fmt.Errorf("codex daemon stop: %v: %s", err, strings.TrimSpace(string(out)))
					}
					return "", nil
				},
			})
		}
	} else {
		res.NotApplicable = append(res.NotApplicable, "Codex background server setting: codex is not installed")
	}

	// 7. Permission allow rules
	if env.cliInstalled("claude") && !RulePresent(env.ClaudeSettingsPath(), ClaudeRule) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("allow %s in %s (a backup is written first), so Claude Code in auto mode may run huddle; Grok reads this rule too", ClaudeRule, env.ClaudeSettingsPath()),
			Action: func() (string, error) {
				return "", AddRule(env.ClaudeSettingsPath(), ClaudeRule)
			},
		})
	}
	if env.cliInstalled("agy") && !RulePresent(env.AgySettingsPath(), AgyRule) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("allow %s in %s (a backup is written first): huddle runs outside agy's command sandbox, which would otherwise ask every time", AgyRule, env.AgySettingsPath()),
			Action: func() (string, error) {
				return "", AddRule(env.AgySettingsPath(), AgyRule)
			},
		})
	}

	// 8. Daemon service (macOS LaunchAgent, Linux systemd user unit, Windows scheduled task)
	svcSt := CheckService(env, targetBin)
	needSvc := !svcSt.FileMatches || (!env.SkipServiceControl() && !svcSt.Loaded)
	if env.GOOS == "windows" && env.SkipServiceControl() {
		res.NotApplicable = append(res.NotApplicable, "daemon service (Windows scheduled task): skipped (HUDDLE_SERVICE=none)")
	} else if needSvc {
		var desc string
		switch env.GOOS {
		case "darwin":
			if env.SkipServiceControl() {
				desc = fmt.Sprintf("write LaunchAgent plist to %s (HUDDLE_SERVICE=none: write file without loading into launchd)", svcSt.FilePath)
			} else {
				desc = fmt.Sprintf("install and start macOS LaunchAgent %s (%s daemon, RunAtLoad + KeepAlive)", svcSt.FilePath, targetBin)
			}
		case "linux":
			if env.SkipServiceControl() {
				desc = fmt.Sprintf("write systemd user unit to %s (HUDDLE_SERVICE=none: write file without enabling)", svcSt.FilePath)
			} else {
				desc = fmt.Sprintf("install and start Linux systemd user unit %s (%s daemon)", svcSt.FilePath, targetBin)
			}
		case "windows":
			desc = fmt.Sprintf("register and start Windows logon scheduled task %s (%s daemon)", WindowsTaskName, targetBin)
		}
		res.Steps = append(res.Steps, Step{
			Description: desc,
			Action: func() (string, error) {
				return InstallService(env, targetBin)
			},
		})
	}

	// 9. Desktop app MCP entries (each only when installed, each its own step)
	if env.ChatGPTDesktopInstalled() {
		wantURL, hasToken, _ := env.DesiredMCPURL(true)
		curURL := CodexMCPURL(env.CodexConfigPath())
		if !hasToken || curURL != wantURL {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("configure ChatGPT desktop MCP in %s ([mcp_servers.huddle] url = %s; a backup is written first, other servers untouched)", env.CodexConfigPath(), wantURL),
				Action: func() (string, error) {
					actualURL, _, err := env.DesiredMCPURL(false)
					if err != nil {
						return "", err
					}
					return "", SetCodexMCPURL(env.CodexConfigPath(), actualURL)
				},
			})
		}
	} else {
		res.NotApplicable = append(res.NotApplicable, "ChatGPT desktop MCP ([mcp_servers.huddle] in ~/.codex/config.toml): ChatGPT desktop is not installed")
	}

	if env.ClaudeDesktopInstalled() {
		cfgPath := env.ClaudeDesktopConfigPath()
		curCmd, curArgs, present := ClaudeDesktopMCPConfig(cfgPath)
		matches := present && curCmd == targetBin && len(curArgs) == 1 && curArgs[0] == "mcp"
		if !matches {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("configure Claude Desktop MCP in %s (mcpServers.huddle -> %s mcp; a backup is written first, other servers untouched)", cfgPath, targetBin),
				Action: func() (string, error) {
					return "", SetClaudeDesktopMCP(cfgPath, targetBin)
				},
			})
		}
	} else {
		res.NotApplicable = append(res.NotApplicable, fmt.Sprintf("Claude Desktop MCP (%s): Claude Desktop is not installed", env.ClaudeDesktopConfigPath()))
	}

	return res
}

// RunInstall executes `huddle install [--yes]`. Returns process exit code.
func RunInstall(env Env, yes bool, stdin io.Reader, stdout, stderr io.Writer) int {
	if env.SkillSource == "" {
		fmt.Fprintln(stderr, "huddle install: cannot locate skill folder containing agents.toml (set HUDDLE_SKILL_DIR or run from the huddle skill folder).")
		return 1
	}
	_, hcErr := env.findHC()
	_, herdrErr := env.findHerdr()
	if hcErr != nil && herdrErr != nil {
		fmt.Fprintln(stderr, "huddle install: neither hc (herdr-app) nor herdr is installed. Install herdr-app or herdr first.")
		return 1
	}
	anyCLI := false
	for _, k := range config.Kinds {
		if env.cliInstalled(k) {
			anyCLI = true
			break
		}
	}
	if !anyCLI {
		fmt.Fprintln(stderr, "huddle install: none of claude, codex, kimi, grok or agy is installed; install a coding agent first.")
		return 1
	}
	if newerCopy := env.OtherNewerCopy(env.SkillSource); newerCopy != "" {
		fmt.Fprintf(stderr, "huddle install: %s holds a newer huddle (%s) than this one (%s); run %s install instead.\n",
			newerCopy, VersionOf(newerCopy), env.Version, filepath.Join(newerCopy, "bin", "huddle"))
		return 1
	}

	before := VersionOf(env.SkillHome())
	plan := PlanInstall(env)

	if len(plan.Steps) == 0 {
		fmt.Fprintf(stdout, "huddle %s is installed; nothing to do.\n", env.Version)
		printNotApplicable(stdout, plan.NotApplicable)
		return 0
	}

	task := fmt.Sprintf("install huddle %s", env.Version)
	if before != "" && before != env.Version {
		task = fmt.Sprintf("update huddle %s to %s", before, env.Version)
	}
	fmt.Fprintf(stdout, "huddle install will %s:\n", task)
	for i, s := range plan.Steps {
		fmt.Fprintf(stdout, "  %d. %s\n", i+1, s.Description)
	}
	printNotApplicable(stdout, plan.NotApplicable)

	if !confirmPrompt(yes, stdin, stdout, stderr) {
		return 2
	}
	if code := runSteps(plan.Steps, stdout, stderr); code != 0 {
		return code
	}

	onPath := pathContainsDir(env.PATH, filepath.Dir(env.LocalBinLink()))
	if before != "" && onPath {
		if before != env.Version {
			fmt.Fprintf(stdout, "\nhuddle is updated to %s. Your profiles, charters, and MCP token are kept. Check with: huddle doctor\n", env.Version)
		}
		return 0
	}
	fmt.Fprintln(stdout, "\nNext:")
	if !onPath && env.GOOS != "windows" {
		fmt.Fprintf(stdout, "  - %s is not on your PATH. Add it in your shell profile, e.g.\n      echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.zshrc\n    then open a new terminal.\n", filepath.Dir(env.LocalBinLink()))
	}
	fmt.Fprintln(stdout, "  - Open herdr-app (or herdr) and restart any already-running coding agents so they pick up the updated skill.")
	fmt.Fprintln(stdout, "  - Check everything with: huddle doctor")
	return 0
}

// --- Uninstall planning & execution ---

// PlanUninstall builds the ordered list of uninstall steps.
func PlanUninstall(env Env, purge bool) PlanResult {
	var res PlanResult

	// 1. Daemon service
	svcFile := ServiceFilePath(env)
	if env.GOOS == "windows" {
		if !env.SkipServiceControl() && CheckService(env, env.TargetBinary()).Loaded {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("remove Windows scheduled task %s", WindowsTaskName),
				Action:      func() (string, error) { return UninstallService(env) },
			})
		}
	} else if svcFile != "" && fileExists(svcFile) {
		desc := fmt.Sprintf("unload and remove daemon service %s", svcFile)
		if env.SkipServiceControl() {
			desc = fmt.Sprintf("remove daemon service file %s (HUDDLE_SERVICE=none)", svcFile)
		}
		res.Steps = append(res.Steps, Step{
			Description: desc,
			Action:      func() (string, error) { return UninstallService(env) },
		})
	}

	// 2. Running daemon in RuntimeDir
	if pid := probeRunningDaemonPID(env.RuntimeDir); pid > 0 {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("stop running huddle daemon (pid %d)", pid),
			Action: func() (string, error) {
				return "", stopDaemonPID(pid, filepath.Join(env.RuntimeDir, "huddle.sock"))
			},
		})
	}

	// 3. herdr plugin unlink
	if herdrBin, err := env.findHerdr(); err == nil && herdrBin != "" {
		if _, linked := env.herdrPluginPath(herdrBin); linked {
			res.Steps = append(res.Steps, Step{
				Description: "unlink the herdr plugin huddle",
				Action:      func() (string, error) { return env.unlinkHerdrPlugin(herdrBin) },
			})
		}
	}

	// 4. Desktop MCP entries
	if CodexMCPURL(env.CodexConfigPath()) != "" {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove [mcp_servers.huddle] from %s (leaving other servers and [features] untouched)", env.CodexConfigPath()),
			Action:      func() (string, error) { return "", RemoveCodexMCPServer(env.CodexConfigPath()) },
		})
	}
	if _, _, present := ClaudeDesktopMCPConfig(env.ClaudeDesktopConfigPath()); present {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove mcpServers.huddle from %s (leaving other servers untouched)", env.ClaudeDesktopConfigPath()),
			Action:      func() (string, error) { return "", RemoveClaudeDesktopMCP(env.ClaudeDesktopConfigPath()) },
		})
	}

	// 5. PATH binary link or Windows shim + user PATH
	if env.GOOS == "windows" {
		shimDir := WindowsShimDir(env.Home, env.LocalAppData)
		shimPath := filepath.Join(shimDir, "huddle.cmd")
		if fileExists(shimPath) {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("remove %s", shimPath),
				Action:      func() (string, error) { return "", os.Remove(shimPath) },
			})
		}
		if !env.SkipServiceControl() && pathContainsDir(env.PATH, shimDir) {
			res.Steps = append(res.Steps, Step{
				Description: fmt.Sprintf("remove %s from Windows user PATH", shimDir),
				Action: func() (string, error) {
					cmd := exec.Command("powershell", "-NoProfile", "-Command", WindowsRemoveUserPATHCommand(shimDir))
					_ = cmd.Run()
					return "", nil
				},
			})
		}
	} else if linkPath := env.LocalBinLink(); isSymlink(linkPath) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove %s", linkPath),
			Action:      func() (string, error) { return "", os.Remove(linkPath) },
		})
	}

	// 6. Per-CLI skill links/copies
	claudeSkill := env.ClaudeSkillPath()
	if isSymlink(claudeSkill) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove the link %s", claudeSkill),
			Action:      func() (string, error) { return "", os.Remove(claudeSkill) },
		})
	} else if env.GOOS == "windows" && dirExists(claudeSkill) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove Claude Code's copy %s", claudeSkill),
			Action:      func() (string, error) { return "", os.RemoveAll(claudeSkill) },
		})
	}
	agySkill := env.AgySkillPath()
	if dirExists(agySkill) && !isSymlink(agySkill) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove agy's copy %s", agySkill),
			Action:      func() (string, error) { return "", os.RemoveAll(agySkill) },
		})
	}

	// 7. Permission allow rules
	if RulePresent(env.ClaudeSettingsPath(), ClaudeRule) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove %s from %s", ClaudeRule, env.ClaudeSettingsPath()),
			Action:      func() (string, error) { return "", RemoveRule(env.ClaudeSettingsPath(), ClaudeRule) },
		})
	}
	if RulePresent(env.AgySettingsPath(), AgyRule) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove %s from %s", AgyRule, env.AgySettingsPath()),
			Action:      func() (string, error) { return "", RemoveRule(env.AgySettingsPath(), AgyRule) },
		})
	}

	// 8. Runtime dir (only when it exists)
	if env.RuntimeDir != "" && dirExists(env.RuntimeDir) {
		rt := env.RuntimeDir
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove huddle's runtime folder %s", rt),
			Action:      func() (string, error) { return "", os.RemoveAll(rt) },
		})
	}

	// 9. Config dir (--purge only)
	if purge && env.ConfigDir != "" && dirExists(env.ConfigDir) {
		cfg := env.ConfigDir
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove your profiles, charters, and MCP token in %s", cfg),
			Action:      func() (string, error) { return "", os.RemoveAll(cfg) },
		})
	}

	// 10. Skill home copy (~/.agents/skills/huddle)
	home := env.SkillHome()
	if dirExists(home) && !isSymlink(home) {
		res.Steps = append(res.Steps, Step{
			Description: fmt.Sprintf("remove the installed copy %s", home),
			Action:      func() (string, error) { return "", os.RemoveAll(home) },
		})
	}

	return res
}

// RunUninstall executes `huddle uninstall [--yes] [--purge]`.
func RunUninstall(env Env, yes, purge bool, stdin io.Reader, stdout, stderr io.Writer) int {
	plan := PlanUninstall(env, purge)
	if len(plan.Steps) == 0 {
		fmt.Fprintln(stdout, "huddle is not installed; nothing to do.")
		return 0
	}

	fmt.Fprintln(stdout, "huddle uninstall will:")
	for i, s := range plan.Steps {
		fmt.Fprintf(stdout, "  %d. %s\n", i+1, s.Description)
	}
	if !confirmPrompt(yes, stdin, stdout, stderr) {
		return 2
	}
	code := runSteps(plan.Steps, stdout, stderr)

	fmt.Fprintln(stdout, "\nLeft in place:")
	if env.claudeCopyOwnedElsewhere() {
		fmt.Fprintf(stdout, "  - %s: your skill installer put it there; remove it the same way.\n", env.ClaudeSkillPath())
	}
	if !purge && dirExists(env.ConfigDir) {
		fmt.Fprintf(stdout, "  - %s (your profiles, charters, and MCP token); --purge removes it.\n", env.ConfigDir)
	}
	if _, err := env.findHerdr(); err == nil {
		fmt.Fprintln(stdout, "  - herdr's integrations for your CLIs (herdr integration uninstall <cli> removes one).")
	}
	if env.cliInstalled("codex") && !env.CodexDaemonOn() {
		fmt.Fprintf(stdout, "  - features.daemon_auto_start = false in %s; delete that line to restore Codex's default.\n", env.CodexConfigPath())
	}
	return code
}

// --- Daemon probing (without auto-start) ---

// ProbeDaemonStatus connects directly to <runtimeDir>/huddle.sock without auto-starting.
func ProbeDaemonStatus(runtimeDir string) (*ipc.StatusResult, error) {
	sock := filepath.Join(runtimeDir, "huddle.sock")
	conn, err := net.DialTimeout("unix", sock, 500*time.Millisecond)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	req := ipc.Request{
		Op:   ipc.OpStatus,
		From: ipc.CurrentFrom(),
	}
	if err := ipc.WriteMessage(conn, req); err != nil {
		return nil, err
	}
	var resp ipc.Response
	if err := ipc.ReadMessage(conn, &resp); err != nil {
		return nil, err
	}
	if !resp.OK {
		if resp.Error != nil {
			return nil, resp.Error
		}
		return nil, errors.New("daemon returned status error")
	}
	var st ipc.StatusResult
	if err := json.Unmarshal(resp.Result, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func probeRunningDaemonPID(runtimeDir string) int {
	if st, err := ProbeDaemonStatus(runtimeDir); err == nil && st.PID > 0 {
		return st.PID
	}
	return 0
}

func stopDaemonPID(pid int, sockPath string) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	if runtime.GOOS == "windows" {
		_ = proc.Kill()
	} else {
		_ = proc.Signal(syscall.SIGTERM)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); os.IsNotExist(err) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// --- Shared CLI interaction helpers ---

func printNotApplicable(w io.Writer, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintln(w, "\nSkipped (not applicable):")
	for _, s := range items {
		fmt.Fprintf(w, "  - %s\n", s)
	}
}

func confirmPrompt(yes bool, stdin io.Reader, stdout, stderr io.Writer) bool {
	if yes {
		return true
	}
	isTTY := false
	if f, ok := stdin.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 {
			nullFi, nullErr := os.Stat(os.DevNull)
			if nullErr != nil || !os.SameFile(fi, nullFi) {
				isTTY = true
			}
		}
	}
	if !isTTY {
		fmt.Fprintln(stderr, "\nRe-run with --yes to apply.")
		return false
	}
	fmt.Fprint(stdout, "\nProceed? [y/N] ")
	br := bufio.NewReader(stdin)
	line, _ := br.ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans != "y" && ans != "yes" {
		fmt.Fprintln(stdout, "Nothing changed.")
		return false
	}
	return true
}

func runSteps(steps []Step, stdout, stderr io.Writer) int {
	for _, s := range steps {
		note, err := s.Action()
		if err != nil {
			fmt.Fprintf(stderr, "failed: %s\n  %v\n", s.Description, err)
			return 1
		}
		if note != "" {
			fmt.Fprintf(stdout, "skipped: %s\n  %s\n", s.Description, note)
		} else {
			fmt.Fprintf(stdout, "done: %s\n", s.Description)
		}
	}
	return 0
}
