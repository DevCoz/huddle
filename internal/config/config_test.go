package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLoadFromUserFileIsWholeConfig(t *testing.T) {
	skillDir := t.TempDir()
	cfgDir := t.TempDir()

	skillTOML := `
[limits]
max_children = 6
max_subagents = 12

[main.grok]
args = ["--allow", "Bash(huddle *)"]

[profile.claude]
kind = "claude"
args = ["--permission-mode", "auto"]
use = "skill claude"

[profile.codex]
kind = "codex"
args = ["--no-alt-screen"]
use = "skill codex"

[profile.kimi]
kind = "kimi"
args = ["-y"]
use = "skill kimi"

[profile.kimi-scan]
kind = "kimi"
args = ["-y"]
after_start = ["/swarm on"]
use = "skill kimi-scan"

[profile.grok]
kind = "grok"
args = ["--no-alt-screen"]
use = "skill grok"
`
	if err := os.WriteFile(filepath.Join(skillDir, "agents.toml"), []byte(skillTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Without a user file, skill defaults load and Source names the skill file.
	fallbackCfg, err := LoadFrom(skillDir, cfgDir)
	if err != nil {
		t.Fatalf("LoadFrom without user file: %v", err)
	}
	wantSkill := filepath.Join(skillDir, "agents.toml")
	if fallbackCfg.Source != wantSkill {
		t.Fatalf("Source = %q, want %q", fallbackCfg.Source, wantSkill)
	}
	wantSkillOrder := []string{"claude", "codex", "kimi", "kimi-scan", "grok"}
	if !slices.Equal(fallbackCfg.ProfileOrder, wantSkillOrder) {
		t.Fatalf("fallback ProfileOrder = %v, want %v", fallbackCfg.ProfileOrder, wantSkillOrder)
	}
	if fallbackCfg.Limits.MaxChildren != 6 || fallbackCfg.Limits.MaxSubagents != 12 {
		t.Fatalf("fallback Limits = %+v, want {6 12}", fallbackCfg.Limits)
	}

	// 2. Once user agents.toml exists, it is the whole config: removed skill
	// profiles and skill [main.*]/[limits] do not leak through, while built-in
	// non-profile fallbacks (empty [main.<kind>] and default limits) still apply.
	userTOML := `
[main.claude]
args = ["--model", "sonnet"]

[profile.claude]
kind = "claude"
args = ["--permission-mode", "auto"]
use = "user claude"

[profile.codex-xhigh]
kind = "codex"
args = ["--no-alt-screen", "--approve-for-me"]
use = "user codex"

[profile.grok-build]
kind = "grok"
args = ["--no-alt-screen"]
use = "user grok"
`
	userPath := filepath.Join(cfgDir, "agents.toml")
	if err := os.WriteFile(userPath, []byte(userTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	userCfg, err := LoadFrom(skillDir, cfgDir)
	if err != nil {
		t.Fatalf("LoadFrom with user file: %v", err)
	}
	if userCfg.Source != userPath {
		t.Fatalf("Source = %q, want %q", userCfg.Source, userPath)
	}
	wantUserOrder := []string{"claude", "codex-xhigh", "grok-build"}
	if !slices.Equal(userCfg.ProfileOrder, wantUserOrder) {
		t.Fatalf("user ProfileOrder = %v, want %v", userCfg.ProfileOrder, wantUserOrder)
	}
	for _, removed := range []string{"codex", "kimi", "kimi-scan", "grok"} {
		if _, exists := userCfg.Profiles[removed]; exists {
			t.Fatalf("skill profile %q leaked into user config", removed)
		}
	}
	// Missing limits in user file keep built-in defaults (4, 10), not skill's (6, 12).
	if userCfg.Limits.MaxChildren != DefaultMaxChildren || userCfg.Limits.MaxSubagents != DefaultMaxSubagents {
		t.Fatalf("user Limits = %+v, want built-in defaults {%d %d}", userCfg.Limits, DefaultMaxChildren, DefaultMaxSubagents)
	}
	// Omitted [main.grok] and [main.kimi] keep built-in empty fallback, not skill's [main.grok].
	if len(userCfg.Mains["grok"].Args) != 0 {
		t.Fatalf("skill [main.grok] leaked into user config: %v", userCfg.Mains["grok"].Args)
	}
	if m, ok := userCfg.Mains["kimi"]; !ok || m.Kind != "kimi" || len(m.Args) != 0 {
		t.Fatalf("missing built-in [main.kimi] fallback: ok=%v main=%+v", ok, m)
	}
	if !slices.Equal(userCfg.Mains["claude"].Args, []string{"--model", "sonnet"}) {
		t.Fatalf("user [main.claude] args = %v", userCfg.Mains["claude"].Args)
	}
}

func TestLoadFromEmptyAndInvalidUserFile(t *testing.T) {
	skillDir := t.TempDir()
	cfgDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(skillDir, "agents.toml"), []byte("[profile.claude]\nkind = \"claude\"\n"), 0o644)

	// Empty user file yields zero profiles (does not fall back to skill profiles).
	userPath := filepath.Join(cfgDir, "agents.toml")
	if err := os.WriteFile(userPath, []byte("# no profiles\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(skillDir, cfgDir)
	if err != nil {
		t.Fatalf("empty user file should load cleanly: %v", err)
	}
	if cfg.Source != userPath || len(cfg.Profiles) != 0 || len(cfg.ProfileOrder) != 0 {
		t.Fatalf("unexpected config for empty user file: source=%q profiles=%v", cfg.Source, cfg.ProfileOrder)
	}
	if len(cfg.Mains) != len(Kinds) {
		t.Fatalf("expected built-in mains for all %d kinds, got %d", len(Kinds), len(cfg.Mains))
	}

	// Broken user file errors rather than silently falling back to skill file.
	if err := os.WriteFile(userPath, []byte("[profile.bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFrom(skillDir, cfgDir); err == nil {
		t.Fatalf("expected parse error for invalid user agents.toml")
	}
}
