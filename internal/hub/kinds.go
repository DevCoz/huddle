package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/DevriesL/huddle/internal/backend"
)

var (
	nonSlugRe  = regexp.MustCompile(`[^a-z0-9-]+`)
	multiHypRe = regexp.MustCompile(`-{2,}`)
)

// DetectKind returns the huddle CLI kind ("claude", "codex", "kimi", "grok", "agy")
// if rec is a live terminal whose program reports status via OSC 7501 and matches
// one of the five supported CLIs. Otherwise returns "".
func DetectKind(rec backend.TermRecord) string {
	if rec.State != "" && rec.State != "live" {
		return ""
	}
	if !rec.Reported || !rec.HasStatus {
		return ""
	}
	if kind := mapAppWord(rec.StatusApp); kind != "" {
		return kind
	}
	if len(rec.ForegroundArgv) > 0 {
		if kind := mapArgv0(rec.ForegroundArgv[0]); kind != "" {
			return kind
		}
	}
	return ""
}

func mapAppWord(app string) string {
	switch strings.ToLower(strings.TrimSpace(app)) {
	case "claude-code", "claude":
		return "claude"
	case "codex", "codex-cli":
		return "codex"
	case "kimi", "kimi-code", "kimi-cli":
		return "kimi"
	case "grok", "grok-cli":
		return "grok"
	case "antigravity", "agy":
		return "agy"
	default:
		return ""
	}
}

func mapArgv0(argv0 string) string {
	base := strings.TrimRight(argv0, `/\`)
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	base = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(base), ".exe"))
	switch base {
	case "claude":
		return "claude"
	case "codex":
		return "codex"
	case "kimi", "kimi-code":
		return "kimi"
	case "grok":
		return "grok"
	case "agy":
		return "agy"
	default:
		return ""
	}
}

// DisplayName returns the human-readable CLI name for message headers.
func DisplayName(kind string) string {
	switch kind {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "kimi":
		return "Kimi"
	case "grok":
		return "Grok"
	case "agy":
		return "Antigravity"
	default:
		return kind
	}
}

// Slug matches huddle 1.x's agents.slug rule.
func Slug(text string) string {
	out := nonSlugRe.ReplaceAllString(strings.ToLower(text), "-")
	out = multiHypRe.ReplaceAllString(out, "-")
	out = strings.Trim(out, "-")
	if len(out) > 0 && out[0] >= 'a' && out[0] <= 'z' {
		return out
	}
	return strings.TrimRight("w-"+out, "-")
}

// MainID computes <project-folder-slug>-<identity>, capped at 40 chars (1.x main_id).
func MainID(project, identity string) string {
	trimmed := strings.TrimRight(project, `/\`)
	base := filepath.Base(trimmed)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "root"
	}
	workspace := Slug(base)
	id := Slug(identity)
	if strings.HasPrefix(id, workspace+"-") {
		return trimCap(id, 40)
	}
	room := 40 - len(id) - 1
	if room < 12 {
		room = 12
	}
	ws := trimCap(workspace, room)
	return trimCap(ws+"-"+id, 40)
}

func trimCap(s string, maxLen int) string {
	if len(s) > maxLen {
		s = s[:maxLen]
	}
	return strings.TrimRight(s, "-")
}

// UniqueMainID appends -2, -3, ... when base is already taken, keeping <= 40 chars.
func UniqueMainID(base string, taken map[string]bool) string {
	if !taken[base] {
		return base
	}
	for n := 2; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		prefix := base
		if len(prefix)+len(suffix) > 40 {
			prefix = trimCap(prefix, 40-len(suffix))
		}
		cand := prefix + suffix
		if !taken[cand] {
			return cand
		}
	}
}

// ProjectRoot returns the git top-level directory for cwd, else cwd itself.
func ProjectRoot(ctx context.Context, cwd string) string {
	if cwd == "" {
		home, _ := os.UserHomeDir()
		return home
	}
	gitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(gitCtx, "git", "-C", cwd, "rev-parse", "--show-toplevel").Output()
	if err == nil {
		if top := strings.TrimSpace(string(out)); top != "" {
			return top
		}
	}
	return cwd
}

// ShortenHome replaces the current user's home directory prefix with "~".
func ShortenHome(p string) string {
	if p == "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	home = strings.TrimRight(home, `/\`)
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+"/") || strings.HasPrefix(p, home+`\`) {
		return "~" + p[len(home):]
	}
	return p
}

// AtomicWriteJSON writes v as JSON to path via a temp file + rename (mode 0600).
func AtomicWriteJSON(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := fmt.Sprintf("%s.%d.%s.part", path, os.Getpid(), randomHex(4))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
