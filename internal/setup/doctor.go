package setup

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/DevriesL/huddle/internal/config"
)

// Verified versions huddle 2.0 selftest passed with.
var verifiedVersions = map[string]string{
	"hc":     "0.1.22",
	"herdr":  "0.9.5",
	"claude": "2.1.332",
	"codex":  "0.172.0",
	"kimi":   "2.7.3",
	"grok":   "1.0.92",
	"agy":    "1.5.18",
}

var semverRE = regexp.MustCompile(`\d+\.\d+\.\d+`)

type doctorReport struct {
	w      io.Writer
	failed int
}

func (r *doctorReport) line(status, what, hint string) {
	mark := "·"
	switch status {
	case "ok":
		mark = "✓"
	case "warn":
		mark = "!"
	case "fail":
		mark = "✗"
		r.failed++
	case "info":
		mark = "·"
	}
	fmt.Fprintf(r.w, "  %s %s\n", mark, what)
	if hint != "" {
		fmt.Fprintf(r.w, "      → %s\n", hint)
	}
}

func runQuickCmd(timeout time.Duration, envVars []string, bin string, args ...string) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = os.TempDir()
	if len(envVars) > 0 {
		cmd.Env = envVars
	}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), text
		}
		if text == "" {
			text = err.Error()
		}
		return 127, text
	}
	return 0, text
}

func extractVersion(out string) string {
	if m := semverRE.FindString(out); m != "" {
		return m
	}
	return "?"
}

// RunDoctor checks installation, daemon/service, backends, CLIs, and desktop MCP
// configuration without modifying anything on disk. Returns 0 if healthy, 1 if any check failed.
func RunDoctor(env Env, stdout io.Writer) int {
	r := &doctorReport{w: stdout}
	checkDoctorInstall(env, r)
	checkDoctorDaemon(env, r)
	checkDoctorBackends(env, r)
	checkDoctorCLIs(env, r)

	if r.failed == 0 {
		fmt.Fprintln(stdout, "\nall checks passed")
		return 0
	}
	fmt.Fprintf(stdout, "\n%d problem(s) found\n", r.failed)
	return 1
}

func checkDoctorInstall(env Env, r *doctorReport) {
	src := env.SkillSource
	if src == "" {
		src = "(skill folder not found)"
	}
	fmt.Fprintf(r.w, "install (huddle %s, %s)\n", env.Version, src)

	fix := "huddle install --yes"
	home := env.SkillHome()
	if !dirExists(home) {
		hint := fix
		if env.SkillSource != "" {
			hint = filepath.Join(env.SkillSource, "bin", "huddle") + " install --yes"
		}
		r.line("fail", fmt.Sprintf("not installed (%s is missing)", home), hint)
		return
	}

	if newer := env.OtherNewerCopy(home); newer != "" {
		r.line("fail", fmt.Sprintf("%s holds a newer huddle (%s) than the installed one (%s)", newer, VersionOf(newer), VersionOf(home)),
			filepath.Join(newer, "bin", "huddle")+" install --yes")
	} else {
		current := env.SkillSource == "" || samePlace(env.SkillSource, home) || SameTree(env.SkillSource, home)
		if current {
			r.line("ok", fmt.Sprintf("installed copy %s (v%s)", home, nonEmpty(VersionOf(home), env.Version)), "")
		} else {
			r.line("warn", fmt.Sprintf("installed copy %s differs from this folder (%s)", home, env.SkillSource),
				filepath.Join(env.SkillSource, "bin", "huddle")+" install --yes, if this folder is newer")
		}
	}

	targetBin := env.TargetBinary()
	if env.GOOS == "windows" {
		shimPath := env.LocalBinLink()
		raw, err := os.ReadFile(shimPath)
		if err == nil && string(raw) == RenderWindowsShim(targetBin) {
			r.line("ok", fmt.Sprintf("%s -> %s", shimPath, targetBin), "")
		} else {
			r.line("fail", fmt.Sprintf("Windows shim %s missing or outdated", shimPath), fix)
		}
		shimDir := filepath.Dir(shimPath)
		if pathContainsDir(env.PATH, shimDir) {
			r.line("ok", fmt.Sprintf("%s on PATH", shimDir), "")
		} else {
			r.line("fail", fmt.Sprintf("%s not on PATH", shimDir), fix+" (then open a new terminal)")
		}
	} else {
		linkPath := env.LocalBinLink()
		linked := isSymlink(linkPath) && samePlace(linkPath, targetBin)
		if linked {
			r.line("ok", fmt.Sprintf("%s -> %s", linkPath, targetBin), "")
		} else {
			r.line("fail", fmt.Sprintf("%s -> %s", linkPath, targetBin), fix)
		}
		linkDir := filepath.Dir(linkPath)
		if pathContainsDir(env.PATH, linkDir) {
			r.line("ok", fmt.Sprintf("%s on PATH", linkDir), "")
		} else {
			r.line("fail", fmt.Sprintf("%s not on PATH", linkDir), `add to shell profile: export PATH="$HOME/.local/bin:$PATH"`)
		}
	}

	// Per-CLI skill copies/links
	for _, sc := range env.skillCopies() {
		if sc.How == "link" {
			ok := (isSymlink(sc.Path) && samePlace(sc.Path, home)) || env.claudeCopyOwnedElsewhere()
			r.line(okOrFail(ok), fmt.Sprintf("%s reads the skill (%s)", sc.CLI, sc.Path), hintIfFail(ok, fix))
		} else {
			ok := SameTree(home, sc.Path)
			r.line(okOrFail(ok), fmt.Sprintf("%s reads a current copy of the skill (%s)", sc.CLI, sc.Path), hintIfFail(ok, fix))
		}
	}

	// agents.toml validation (same rule as config.Load: user file alone if present, else skill defaults)
	skillCfgDir := env.SkillSource
	if skillCfgDir == "" || !fileExists(filepath.Join(skillCfgDir, "agents.toml")) {
		skillCfgDir = home
	}
	if cfg, err := config.LoadFrom(skillCfgDir, env.ConfigDir); err != nil {
		target := config.ResolvePath(skillCfgDir, env.ConfigDir)
		if target == "" {
			target = filepath.Join(env.ConfigDir, "agents.toml")
		}
		r.line("fail", fmt.Sprintf("agents.toml does not load: %v", err), fmt.Sprintf("fix %s", target))
	} else {
		var avail []string
		for _, name := range cfg.ProfileOrder {
			if env.cliInstalled(cfg.Profiles[name].Kind) {
				avail = append(avail, name)
			}
		}
		r.line("ok", fmt.Sprintf("profiles: %s (%s)", nonEmpty(strings.Join(avail, ", "), "none"), cfg.Source), "")
	}

	// herdr integrations & plugin (only when herdr is installed)
	if herdrBin, err := env.findHerdr(); err == nil && herdrBin != "" {
		missing := env.missingHerdrIntegrations(herdrBin)
		if len(missing) == 0 {
			r.line("ok", "herdr integrations for your CLIs", "")
		} else {
			r.line("fail", fmt.Sprintf("herdr integrations missing for: %s", strings.Join(missing, ", ")), fix)
		}
		linked := env.herdrPluginLinked(herdrBin)
		r.line(okOrFail(linked), "herdr plugin huddle linked to installed copy", hintIfFail(linked, fix))
	}

	// Codex shared daemon & allow rules
	if env.cliInstalled("codex") {
		daemonOn := env.CodexDaemonOn() || env.CodexDaemonRunning()
		if !daemonOn {
			r.line("ok", "Codex runs each session in its own terminal", "")
		} else {
			r.line("fail", "Codex runs sessions in its shared background server", fix)
		}
	}
	if env.cliInstalled("claude") {
		ok := RulePresent(env.ClaudeSettingsPath(), ClaudeRule)
		r.line(okOrFail(ok), fmt.Sprintf("permission rule %s (%s)", ClaudeRule, env.ClaudeSettingsPath()), hintIfFail(ok, fix))
	}
	if env.cliInstalled("agy") {
		ok := RulePresent(env.AgySettingsPath(), AgyRule)
		r.line(okOrFail(ok), fmt.Sprintf("permission rule %s (%s)", AgyRule, env.AgySettingsPath()), hintIfFail(ok, fix))
	}

	// Desktop MCP entries
	if env.ChatGPTDesktopInstalled() {
		wantURL, hasToken, _ := env.DesiredMCPURL(true)
		curURL := CodexMCPURL(env.CodexConfigPath())
		if hasToken && curURL == wantURL {
			r.line("ok", fmt.Sprintf("ChatGPT desktop MCP ([mcp_servers.huddle] in %s points at current token)", env.CodexConfigPath()), "")
		} else if curURL == "" {
			r.line("fail", fmt.Sprintf("ChatGPT desktop MCP ([mcp_servers.huddle]) missing in %s", env.CodexConfigPath()), fix)
		} else {
			r.line("fail", fmt.Sprintf("ChatGPT desktop MCP URL in %s does not match current token/port", env.CodexConfigPath()), fix)
		}
	} else {
		r.line("info", "ChatGPT desktop: not installed", "")
	}

	if env.ClaudeDesktopInstalled() {
		cfgPath := env.ClaudeDesktopConfigPath()
		cmd, args, present := ClaudeDesktopMCPConfig(cfgPath)
		ok := present && cmd == targetBin && len(args) == 1 && args[0] == "mcp"
		if ok {
			r.line("ok", fmt.Sprintf("Claude Desktop MCP (mcpServers.huddle -> %s mcp)", cmd), "")
		} else if !present {
			r.line("fail", fmt.Sprintf("Claude Desktop MCP (mcpServers.huddle) missing in %s", cfgPath), fix)
		} else {
			r.line("fail", fmt.Sprintf("Claude Desktop MCP points to %q %v (expected %q [mcp])", cmd, args, targetBin), fix)
		}
	} else {
		r.line("info", "Claude Desktop: not installed", "")
	}
}

func checkDoctorDaemon(env Env, r *doctorReport) {
	fmt.Fprintln(r.w, "daemon & service")
	targetBin := env.TargetBinary()
	svc := CheckService(env, targetBin)
	if env.SkipServiceControl() {
		if svc.FilePath != "" {
			if svc.FileExists && svc.FileMatches {
				r.line("ok", fmt.Sprintf("daemon service file %s (%s)", svc.FilePath, svc.Detail), "")
			} else if svc.FileExists {
				r.line("fail", fmt.Sprintf("daemon service file %s does not match current binary", svc.FilePath), "huddle install --yes")
			} else {
				r.line("fail", fmt.Sprintf("daemon service file %s is missing", svc.FilePath), "huddle install --yes")
			}
		} else {
			r.line("info", fmt.Sprintf("daemon service: %s", svc.Detail), "")
		}
	} else {
		if svc.FileMatches && svc.Loaded {
			r.line("ok", fmt.Sprintf("daemon service registered (%s)", svc.Detail), "")
		} else {
			r.line("fail", fmt.Sprintf("daemon service not registered or outdated (%s)", svc.Detail), "huddle install --yes")
		}
	}

	st, err := ProbeDaemonStatus(env.RuntimeDir)
	if err != nil {
		if env.SkipServiceControl() {
			r.line("info", "daemon not running (HUDDLE_SERVICE=none)", "huddle status (starts daemon)")
		} else {
			r.line("fail", "daemon not running", "huddle status (starts daemon) or huddle install --yes")
		}
		return
	}
	if st.Version == env.Version {
		r.line("ok", fmt.Sprintf("daemon running (pid %d, version %s, mcp %s)", st.PID, st.Version, st.MCPURL), "")
	} else {
		r.line("fail", fmt.Sprintf("daemon running version %s, binary is %s (pid %d)", st.Version, env.Version, st.PID),
			fmt.Sprintf("restart daemon: kill %d && huddle status", st.PID))
	}
}

func checkDoctorBackends(env Env, r *doctorReport) {
	fmt.Fprintln(r.w, "backends")
	anyBackend := false

	if hcBin, err := env.findHC(); err == nil && hcBin != "" {
		anyBackend = true
		_, verOut := runQuickCmd(10*time.Second, nil, hcBin, "--version")
		ver := extractVersion(verOut)
		if ver == verifiedVersions["hc"] {
			r.line("ok", fmt.Sprintf("hc %s (%s)", ver, hcBin), "")
		} else {
			r.line("warn", fmt.Sprintf("hc %s (tested with %s)", ver, verifiedVersions["hc"]), "huddle selftest")
		}
		code, lsOut := runQuickCmd(10*time.Second, nil, hcBin, "ls", "--json")
		if code == 0 {
			r.line("ok", "hc reachable (herdr-core responding)", "")
		} else {
			r.line("fail", fmt.Sprintf("hc not reachable (%s)", firstLine(lsOut)), "open herdr-app so herdr-core is running")
		}
	} else {
		r.line("info", "hc (herdr-app): not installed", "")
	}

	if herdrBin, err := env.findHerdr(); err == nil && herdrBin != "" {
		anyBackend = true
		_, verOut := runQuickCmd(10*time.Second, nil, herdrBin, "--version")
		ver := extractVersion(verOut)
		if ver == verifiedVersions["herdr"] {
			r.line("ok", fmt.Sprintf("herdr %s (%s)", ver, herdrBin), "")
		} else {
			r.line("warn", fmt.Sprintf("herdr %s (tested with %s)", ver, verifiedVersions["herdr"]), "huddle selftest --backend herdr")
		}
		sess := strings.TrimSpace(os.Getenv("HUDDLE_HERDR_SESSION"))
		if sess == "" {
			sess = "default"
		}
		code, wsOut := runQuickCmd(10*time.Second, env.subprocEnv(), herdrBin, "--session", sess, "workspace", "list")
		if code == 0 {
			r.line("ok", fmt.Sprintf("herdr session %q reachable", sess), "")
		} else if strings.Contains(wsOut, "server_not_running") || strings.Contains(strings.ToLower(wsOut), "not running") {
			r.line("info", fmt.Sprintf("herdr session %q not running", sess), "start herdr if you want to use the herdr backend")
		} else {
			r.line("warn", fmt.Sprintf("herdr session %q check failed: %s", sess, firstLine(wsOut)), "")
		}
	} else {
		r.line("info", "herdr: not installed (optional when hc is present)", "")
	}

	if !anyBackend {
		r.line("fail", "no terminal backend installed (neither hc nor herdr found)", "install herdr-app (hc) or herdr")
	}
}

func checkDoctorCLIs(env Env, r *doctorReport) {
	fmt.Fprintln(r.w, "CLIs")
	for _, kind := range config.Kinds {
		bin := env.findCLI(kind)
		if bin == "" {
			r.line("info", fmt.Sprintf("%s: not installed", kind), "")
			continue
		}
		_, out := runQuickCmd(15*time.Second, nil, bin, "--version")
		ver := extractVersion(out)
		if ver == verifiedVersions[kind] {
			r.line("ok", fmt.Sprintf("%s %s", kind, ver), "")
		} else {
			r.line("warn", fmt.Sprintf("%s %s (huddle was tested with %s)", kind, ver, verifiedVersions[kind]), "huddle selftest "+kind)
		}
	}

	if codexBin := env.findCLI("codex"); codexBin != "" {
		code, out := runQuickCmd(15*time.Second, nil, codexBin, "login", "status")
		ok := code == 0 && strings.Contains(strings.ToLower(out), "logged in")
		r.line(okOrFail(ok), fmt.Sprintf("Codex login: %s", nonEmpty(firstLine(out), "?")), hintIfFail(ok, "codex login"))
	}
	if grokBin := env.findCLI("grok"); grokBin != "" {
		code, out := runQuickCmd(25*time.Second, nil, grokBin, "models")
		ok := code == 0 && strings.Contains(strings.ToLower(out), "logged in")
		r.line(okOrFail(ok), fmt.Sprintf("Grok login: %s", nonEmpty(firstLine(out), "?")), hintIfFail(ok, "grok login"))
	}
	r.line("info", "Claude, Kimi and agy logins cannot be checked without starting a session; huddle selftest does", "")
}

func okOrFail(ok bool) string {
	if ok {
		return "ok"
	}
	return "fail"
}

func hintIfFail(ok bool, hint string) string {
	if ok {
		return ""
	}
	return hint
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
