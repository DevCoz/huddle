package adapters

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/DevriesL/huddle/internal/paths"
)

// Adapter encapsulates per-CLI launch arguments, startup dialogs, mode handling,
// and prompt formatting.
type Adapter interface {
	Kind() string
	InstructionsFlag() bool
	NeedsMarker() bool
	TaskCommands() []string
	LaunchArgs(base []string, identity, sessionID, logPath string) []string
	StartupGate(screen string, trusted bool) (name string, keyBatches [][]string)
	Blocker(screen string) string
	WantedMode(args []string) string
	StartupLogPath(agentID string) string
	StartupDone(logPath string) bool
	ModeStep(screen, wanted string) (keys []string, known bool)
}

var (
	codexHooksRe = regexp.MustCompile(`(?i)hooks? needs? review|hooks? needs? review before it can run`)
	chromeLineRe = regexp.MustCompile(`^[\s─-╿▀-▟●○•·◆◈❙❘✨✹]*$`)
)

// Get returns the Adapter for one of the five supported kinds.
func Get(kind string) Adapter {
	switch kind {
	case "claude":
		return claudeAdapter{}
	case "codex":
		return codexAdapter{}
	case "kimi":
		return kimiAdapter{}
	case "grok":
		return grokAdapter{}
	case "agy":
		return agyAdapter{}
	default:
		return nil
	}
}

// FirstMessage constructs the first prompt sent to a subagent, including its
// transcript-discovery marker, inline identity (for CLIs without a flag), and
// any task-leading after_start slash commands (such as agy's /boost, /swarm).
func FirstMessage(a Adapter, identity, markerLine, prompt string, afterStart []string) string {
	body := prompt
	if !a.InstructionsFlag() && identity != "" {
		body = identity + "\n\n---\n\n" + body
	}
	if a.NeedsMarker() && markerLine != "" {
		body = markerLine + "\n\n" + body
	}
	taskCmds := a.TaskCommands()
	for i := len(afterStart) - 1; i >= 0; i-- {
		cmd := strings.TrimSpace(afterStart[i])
		if slices.Contains(taskCmds, cmd) {
			body = cmd + " " + body
		}
	}
	return body
}

// NonTaskAfterStart returns after_start commands that should be typed before the first prompt.
func NonTaskAfterStart(a Adapter, afterStart []string) []string {
	taskCmds := a.TaskCommands()
	var out []string
	for _, raw := range afterStart {
		cmd := strings.TrimSpace(raw)
		if cmd == "" || slices.Contains(taskCmds, cmd) {
			continue
		}
		out = append(out, cmd)
	}
	return out
}

// Excerpt trims blank/chrome-only lines and keeps the bottom maxLines lines.
func Excerpt(screen string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 14
	}
	rawLines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		trimmed := strings.TrimRight(line, " \t")
		if chromeLineRe.MatchString(trimmed) {
			continue
		}
		kept = append(kept, trimmed)
	}
	if len(kept) > maxLines {
		kept = kept[len(kept)-maxLines:]
	}
	return strings.Join(kept, "\n")
}

// baseAdapter provides default no-op implementations.
type baseAdapter struct{}

func (baseAdapter) InstructionsFlag() bool                            { return true }
func (baseAdapter) NeedsMarker() bool                                 { return true }
func (baseAdapter) TaskCommands() []string                            { return nil }
func (baseAdapter) StartupGate(string, bool) (string, [][]string)     { return "", nil }
func (baseAdapter) Blocker(string) string                             { return "" }
func (baseAdapter) WantedMode([]string) string                        { return "" }
func (baseAdapter) StartupLogPath(string) string                      { return "" }
func (baseAdapter) StartupDone(string) bool                           { return true }
func (baseAdapter) ModeStep(string, string) ([]string, bool)          { return nil, true }

// --- Claude Code ---

type claudeAdapter struct{ baseAdapter }

func (claudeAdapter) Kind() string      { return "claude" }
func (claudeAdapter) NeedsMarker() bool { return false }

func (claudeAdapter) LaunchArgs(base []string, identity, sessionID, _ string) []string {
	args := append([]string(nil), base...)
	if sessionID != "" {
		args = append(args, "--session-id", sessionID)
	}
	if identity != "" {
		args = append(args, "--append-system-prompt", identity)
	}
	return args
}

func (claudeAdapter) StartupGate(screen string, trusted bool) (string, [][]string) {
	if trusted && strings.Contains(screen, "Yes, I trust this folder") {
		return "trust", [][]string{{"down"}, {"enter"}}
	}
	return "", nil
}

// --- Codex ---

type codexAdapter struct{ baseAdapter }

func (codexAdapter) Kind() string { return "codex" }

func (codexAdapter) LaunchArgs(base []string, identity, _, _ string) []string {
	args := make([]string, 0, len(base)+3)
	if !slices.Contains(base, "--no-daemon") {
		args = append(args, "--no-daemon")
	}
	args = append(args, base...)
	if identity != "" {
		encoded, _ := json.Marshal(identity)
		args = append(args, "-c", "developer_instructions="+string(encoded))
	}
	return args
}

func (codexAdapter) Blocker(screen string) string {
	if codexHooksRe.MatchString(screen) {
		return "Codex asks to trust a hook; your user opens codex once in a terminal and chooses to trust it"
	}
	return ""
}

func (codexAdapter) StartupGate(screen string, trusted bool) (string, [][]string) {
	if strings.Contains(screen, "Update now") && strings.Contains(screen, "Skip") {
		return "upgrade", [][]string{{"2"}, {"enter"}}
	}
	if trusted &&
		(strings.Contains(screen, "Trust this folder?") || strings.Contains(screen, "Do you trust the contents")) &&
		strings.Contains(screen, "Trust and continue") {
		return "trust", [][]string{{"1"}, {"enter"}}
	}
	return "", nil
}

// --- Kimi ---

type kimiAdapter struct{ baseAdapter }

func (kimiAdapter) Kind() string           { return "kimi" }
func (kimiAdapter) InstructionsFlag() bool { return false }

func (kimiAdapter) LaunchArgs(base []string, _, _, _ string) []string {
	args := append([]string(nil), base...)
	hasModel := false
	for _, a := range args {
		if a == "-m" || a == "--model" || strings.HasPrefix(a, "--model=") {
			hasModel = true
			break
		}
	}
	if !hasModel {
		// Keep argv long enough that Kimi's process-title rewrite ("kimi-code") isn't truncated.
		args = append(args, "-m", kimiDefaultModel())
	}
	return args
}

func (kimiAdapter) StartupGate(screen string, trusted bool) (string, [][]string) {
	if trusted && strings.Contains(screen, "Trust this folder?") && strings.Contains(screen, "Trust and continue") {
		return "trust", [][]string{{"enter"}}
	}
	return "", nil
}

func kimiDefaultModel() string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		var cfg struct {
			DefaultModel string `toml:"default_model"`
		}
		if _, err := toml.DecodeFile(filepath.Join(home, ".kimi-code", "config.toml"), &cfg); err == nil {
			if m := strings.TrimSpace(cfg.DefaultModel); m != "" {
				return m
			}
		}
	}
	return "kimi-code/k3.1-pro"
}

// --- Grok ---

type grokAdapter struct{ baseAdapter }

func (grokAdapter) Kind() string { return "grok" }

func (grokAdapter) LaunchArgs(base []string, identity, _, _ string) []string {
	args := append([]string(nil), base...)
	if identity != "" {
		args = append(args, "--rules", identity)
	}
	return args
}

func (grokAdapter) StartupGate(screen string, trusted bool) (string, [][]string) {
	if trusted && strings.Contains(screen, "Do you trust the contents of this directory?") {
		return "trust", [][]string{{"y"}}
	}
	return "", nil
}

// --- Antigravity CLI (agy) ---

type agyAdapter struct{ baseAdapter }

const agyLoginDoneMarker = "Experiments refreshed after login"

var agyModeLabels = map[string]bool{
	"plan":         true,
	"accept-edits": true,
	"auto":         true,
}

func (agyAdapter) Kind() string           { return "agy" }
func (agyAdapter) InstructionsFlag() bool { return false }
func (agyAdapter) TaskCommands() []string { return []string{"/boost", "/swarm"} }

func (agyAdapter) LaunchArgs(base []string, _, _, logPath string) []string {
	args := append([]string(nil), base...)
	if logPath != "" {
		args = append(args, "--log-file", logPath)
	}
	return args
}

func (agyAdapter) StartupGate(screen string, trusted bool) (string, [][]string) {
	if trusted &&
		strings.Contains(screen, "Do you trust the contents of this project?") &&
		strings.Contains(screen, "Yes, I trust this folder") {
		return "trust", [][]string{{"enter"}}
	}
	return "", nil
}

func (agyAdapter) WantedMode(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--mode" && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(args[i], "--mode=") {
			return strings.TrimPrefix(args[i], "--mode=")
		}
	}
	return ""
}

func (agyAdapter) StartupLogPath(agentID string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	stamp := time.Now().Format("20060102_150405")
	return filepath.Join(home, ".gemini", "antigravity-cli", "log", "cli-huddle-"+paths.AgentKey(agentID)+"-"+stamp+".log")
}

func (agyAdapter) StartupDone(logPath string) bool {
	if logPath == "" {
		return true
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), agyLoginDoneMarker)
}

func (agyAdapter) ModeStep(screen, wanted string) ([]string, bool) {
	if wanted == "" {
		return nil, true
	}
	var rows []string
	for _, line := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			rows = append(rows, line)
		}
	}
	start := len(rows) - 3
	if start < 0 {
		start = 0
	}
	for i := len(rows) - 1; i >= start; i-- {
		row := rows[i]
		if _, right, ok := strings.Cut(row, "for shortcuts"); ok {
			right = strings.TrimSpace(right)
			if right == "" {
				return nil, false // still starting
			}
			first, _, _ := strings.Cut(right, " · ")
			first = strings.TrimSpace(first)
			cur := "default"
			if agyModeLabels[first] {
				cur = first
			}
			if cur == wanted {
				return nil, true
			}
			return []string{"shift+tab"}, true
		}
	}
	return nil, false
}
