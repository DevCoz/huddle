package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/DevriesL/huddle/internal/paths"
)

// Kinds lists the five supported coding-agent CLI kinds.
var Kinds = []string{"claude", "codex", "kimi", "grok", "agy"}

const (
	DefaultMaxChildren  = 4
	DefaultMaxSubagents = 10
)

// Profile describes one subagent or main-agent launch configuration from agents.toml.
type Profile struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Args       []string `json:"args"`
	AfterStart []string `json:"after_start"`
	Use        string   `json:"use"`
}

// Limits holds live subagent concurrency limits.
type Limits struct {
	MaxChildren  int `json:"max_children"`
	MaxSubagents int `json:"max_subagents"`
}

// Config is the merged view of skill agents.toml overlaid by <config>/agents.toml.
type Config struct {
	Profiles     map[string]Profile
	ProfileOrder []string
	Mains        map[string]Profile
	Limits       Limits
	Source       string
}

type rawAgentsFile struct {
	Limits  map[string]int        `toml:"limits"`
	Main    map[string]rawProfile `toml:"main"`
	Profile map[string]rawProfile `toml:"profile"`
}

type rawProfile struct {
	Kind       string   `toml:"kind"`
	Args       []string `toml:"args"`
	AfterStart []string `toml:"after_start"`
	Use        string   `toml:"use"`
}

// Load reads the skill's agents.toml (if present) and overlays <config>/agents.toml
// (if present). When <config>/agents.toml exists and defines profiles, they overlay
// the base profiles by name; limits and main configs overlay similarly.
func Load() (*Config, error) {
	skillPath := ""
	if sd := paths.SkillDir(); sd != "" {
		p := filepath.Join(sd, "agents.toml")
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			skillPath = p
		}
	}
	userPath, err := paths.UserAgentsTOML()
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(userPath); err != nil || info.IsDir() {
		userPath = ""
	}
	return LoadFiles(skillPath, userPath)
}

// LoadFiles loads basePath and overlays overridePath on top of it.
func LoadFiles(basePath, overridePath string) (*Config, error) {
	if basePath == "" && overridePath == "" {
		return nil, fmt.Errorf("agents.toml not found (set HUDDLE_SKILL_DIR or create <config>/agents.toml)")
	}

	cfg := &Config{
		Profiles: make(map[string]Profile),
		Mains:    make(map[string]Profile),
		Limits: Limits{
			MaxChildren:  DefaultMaxChildren,
			MaxSubagents: DefaultMaxSubagents,
		},
	}
	for _, k := range Kinds {
		cfg.Mains[k] = Profile{Name: "main." + k, Kind: k, Args: []string{}, AfterStart: []string{}}
	}

	apply := func(path string) error {
		if path == "" {
			return nil
		}
		var raw rawAgentsFile
		md, err := toml.DecodeFile(path, &raw)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if v, ok := raw.Limits["max_children"]; ok {
			cfg.Limits.MaxChildren = v
		}
		if v, ok := raw.Limits["max_subagents"]; ok {
			cfg.Limits.MaxSubagents = v
		}
		for kind, rp := range raw.Main {
			if !slices.Contains(Kinds, kind) {
				return fmt.Errorf("%s: main.%s: kind must be one of %s", path, kind, strings.Join(Kinds, ", "))
			}
			p := cfg.Mains[kind]
			if rp.Args != nil {
				p.Args = append([]string(nil), rp.Args...)
			}
			if rp.AfterStart != nil {
				p.AfterStart = append([]string(nil), rp.AfterStart...)
			}
			if strings.TrimSpace(rp.Use) != "" {
				p.Use = strings.TrimSpace(rp.Use)
			}
			cfg.Mains[kind] = p
		}

		// Preserve file definition order for newly added profiles when possible.
		orderedNames := extractProfileOrder(md, raw.Profile)
		for _, name := range orderedNames {
			rp := raw.Profile[name]
			kind := rp.Kind
			if kind == "" {
				if existing, ok := cfg.Profiles[name]; ok {
					kind = existing.Kind
				}
			}
			if !slices.Contains(Kinds, kind) {
				return fmt.Errorf("%s: profile %q: kind must be one of %s", path, name, strings.Join(Kinds, ", "))
			}
			p := Profile{
				Name:       name,
				Kind:       kind,
				Args:       nonNilSlice(rp.Args),
				AfterStart: nonNilSlice(rp.AfterStart),
				Use:        strings.TrimSpace(rp.Use),
			}
			if _, exists := cfg.Profiles[name]; !exists {
				cfg.ProfileOrder = append(cfg.ProfileOrder, name)
			}
			cfg.Profiles[name] = p
		}
		cfg.Source = path
		return nil
	}

	if err := apply(basePath); err != nil {
		return nil, err
	}
	if err := apply(overridePath); err != nil {
		return nil, err
	}
	return cfg, nil
}

func extractProfileOrder(md toml.MetaData, profiles map[string]rawProfile) []string {
	seen := make(map[string]bool, len(profiles))
	ordered := make([]string, 0, len(profiles))
	for _, key := range md.Keys() {
		if len(key) >= 2 && key[0] == "profile" {
			name := key[1]
			if _, ok := profiles[name]; ok && !seen[name] {
				seen[name] = true
				ordered = append(ordered, name)
			}
		}
	}
	// Fallback for any remaining keys.
	var rest []string
	for name := range profiles {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(ordered, rest...)
}

func nonNilSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// FindCLI resolves the executable path for one of the five CLI kinds.
// Checks PATH first, then known user install locations (~/.kimi-code/bin/kimi,
// ~/.local/bin/<kind>, /opt/homebrew/bin/<kind>). Returns "" if not found.
func FindCLI(kind string) string {
	if p, err := exec.LookPath(kind); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	binName := kind
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	var candidates []string
	if home != "" {
		if kind == "kimi" {
			candidates = append(candidates, filepath.Join(home, ".kimi-code", "bin", binName))
		}
		candidates = append(candidates, filepath.Join(home, ".local", "bin", binName))
	}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, filepath.Join("/opt/homebrew/bin", binName))
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}
