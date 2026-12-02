package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DevriesL/huddle/internal/config"
)

func TestTOMLEditPreservesOtherServersAndFormatting(t *testing.T) {
	orig := `# Codex config
model = "gpt-5"

[features]
# keep my comment
something_else = true
daemon_auto_start = true

[mcp_servers.other]
url = "http://127.0.0.1:9999/mcp"
`

	// 1. Set features.daemon_auto_start = false
	step1 := SetTOMLKey(orig, "features", "daemon_auto_start", "false")
	if !strings.Contains(step1, "# keep my comment") {
		t.Fatalf("lost comment in features table:\n%s", step1)
	}
	tbl, ok, err := ReadTOMLTable(step1, "features")
	if err != nil || !ok || tbl["daemon_auto_start"] != false || tbl["something_else"] != true {
		t.Fatalf("unexpected features table: ok=%v err=%v tbl=%#v", ok, err, tbl)
	}

	// 2. Add [mcp_servers.huddle] url = "..." (no bearer field)
	mcpURL := "http://127.0.0.1:47615/mcp/secret-token-123"
	step2 := SetTOMLKey(step1, "mcp_servers.huddle", "url", FormatTOMLString(mcpURL))
	hTbl, ok, err := ReadTOMLTable(step2, "mcp_servers.huddle")
	if err != nil || !ok || hTbl["url"] != mcpURL {
		t.Fatalf("unexpected mcp_servers.huddle table: ok=%v err=%v tbl=%#v\n%s", ok, err, hTbl, step2)
	}
	if _, hasBearer := hTbl["bearer_token_env_var"]; hasBearer {
		t.Fatalf("unexpected bearer field in mcp_servers.huddle: %#v", hTbl)
	}
	oTbl, ok, err := ReadTOMLTable(step2, "mcp_servers.other")
	if err != nil || !ok || oTbl["url"] != "http://127.0.0.1:9999/mcp" {
		t.Fatalf("other MCP server was damaged: %#v", oTbl)
	}

	// 3. Updating url in place is idempotent and preserves other servers
	mcpURL2 := "http://127.0.0.1:47615/mcp/rotated-token"
	step3 := SetTOMLKey(step2, "mcp_servers.huddle", "url", FormatTOMLString(mcpURL2))
	if strings.Count(step3, "[mcp_servers.huddle]") != 1 {
		t.Fatalf("duplicated [mcp_servers.huddle] header:\n%s", step3)
	}
	hTbl2, ok, err := ReadTOMLTable(step3, "mcp_servers.huddle")
	if err != nil || !ok || hTbl2["url"] != mcpURL2 {
		t.Fatalf("updated url mismatch: %#v", hTbl2)
	}

	// 4. Removing [mcp_servers.huddle] leaves [mcp_servers.other] and [features] intact
	step4, removed := RemoveTOMLTable(step3, "mcp_servers.huddle")
	if !removed {
		t.Fatalf("expected mcp_servers.huddle to be removed")
	}
	if _, ok, _ := ReadTOMLTable(step4, "mcp_servers.huddle"); ok {
		t.Fatalf("mcp_servers.huddle still present:\n%s", step4)
	}
	if oTbl2, ok, err := ReadTOMLTable(step4, "mcp_servers.other"); err != nil || !ok || oTbl2["url"] != "http://127.0.0.1:9999/mcp" {
		t.Fatalf("other server missing after removal:\n%s", step4)
	}
	if fTbl2, ok, err := ReadTOMLTable(step4, "features"); err != nil || !ok || fTbl2["daemon_auto_start"] != false {
		t.Fatalf("features damaged after removal:\n%s", step4)
	}
}

func TestClaudeDesktopJSONPreservesOtherServers(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "claude_desktop_config.json")
	orig := `{
  "theme": "dark",
  "mcpServers": {
    "filesystem": {
      "command": "npx",
      "args": ["-y", "mcp-fs"]
    }
  }
}
`
	if err := os.WriteFile(cfgPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetClaudeDesktopMCP(cfgPath, "/home/u/.agents/skills/huddle/bin/darwin-arm64/huddle"); err != nil {
		t.Fatal(err)
	}
	cmd, args, ok := ClaudeDesktopMCPConfig(cfgPath)
	if !ok || cmd != "/home/u/.agents/skills/huddle/bin/darwin-arm64/huddle" || len(args) != 1 || args[0] != "mcp" {
		t.Fatalf("unexpected Claude Desktop huddle config: ok=%v cmd=%q args=%v", ok, cmd, args)
	}
	var raw map[string]any
	b, _ := os.ReadFile(cfgPath)
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["theme"] != "dark" {
		t.Fatalf("lost top-level key: %#v", raw)
	}
	servers := raw["mcpServers"].(map[string]any)
	if _, ok := servers["filesystem"]; !ok {
		t.Fatalf("lost unrelated mcpServer filesystem: %#v", servers)
	}

	if err := RemoveClaudeDesktopMCP(cfgPath); err != nil {
		t.Fatal(err)
	}
	if _, _, present := ClaudeDesktopMCPConfig(cfgPath); present {
		t.Fatalf("huddle entry still present after removal")
	}
	b2, _ := os.ReadFile(cfgPath)
	var raw2 map[string]any
	_ = json.Unmarshal(b2, &raw2)
	if _, ok := raw2["mcpServers"].(map[string]any)["filesystem"]; !ok {
		t.Fatalf("unrelated server lost on removal")
	}
}

func TestVersionOfAndNewerGuard(t *testing.T) {
	dir := t.TempDir()
	v1Dir := filepath.Join(dir, "v1")
	v2Dir := filepath.Join(dir, "v2")
	v3Dir := filepath.Join(dir, "v3")

	_ = os.MkdirAll(filepath.Join(v1Dir, "lib", "huddle"), 0o755)
	_ = os.WriteFile(filepath.Join(v1Dir, "lib", "huddle", "__init__.py"), []byte("__version__ = \"1.1.2\"\n"), 0o644)

	_ = os.MkdirAll(v2Dir, 0o755)
	_ = os.WriteFile(filepath.Join(v2Dir, "herdr-plugin.toml"), []byte("version = \"2.0.0\"\n"), 0o644)

	_ = os.MkdirAll(v3Dir, 0o755)
	_ = os.WriteFile(filepath.Join(v3Dir, "herdr-plugin.toml"), []byte("version = \"2.1.0\"\n"), 0o644)

	if got := VersionOf(v1Dir); got != "1.1.2" {
		t.Fatalf("VersionOf(v1) = %q, want 1.1.2", got)
	}
	if got := VersionOf(v2Dir); got != "2.0.0" {
		t.Fatalf("VersionOf(v2) = %q, want 2.0.0", got)
	}
	if !VersionNewer("2.0.0", "1.1.2") || !VersionNewer("2.1.0", "2.0.0") || VersionNewer("2.0.0", "2.0.0") {
		t.Fatalf("VersionNewer logic broken")
	}

	home := filepath.Join(dir, "home")
	env := Env{
		Home:        home,
		GOOS:        "darwin",
		GOARCH:      "arm64",
		SkillSource: v2Dir,
		Version:     "2.0.0",
		IsolateApps: true,
	}
	if err := CopyTree(v3Dir, env.SkillHome()); err != nil {
		t.Fatal(err)
	}
	if newer := env.OtherNewerCopy(v2Dir); newer != env.SkillHome() {
		t.Fatalf("expected OtherNewerCopy to detect %s, got %q", env.SkillHome(), newer)
	}
}

func makeFakeSkillSource(t *testing.T, goos, goarch string) string {
	t.Helper()
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "herdr-plugin.toml"), []byte("id = \"huddle\"\nversion = \"2.0.0\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "agents.toml"), []byte("[limits]\nmax_children = 4\n[profile.claude]\nkind = \"claude\"\nargs = []\n"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("# huddle\n"), 0o644)
	binDir := filepath.Join(src, "bin", goos+"-"+goarch)
	_ = os.MkdirAll(binDir, 0o755)
	binName := "huddle"
	if goos == "windows" {
		binName = "huddle.exe"
	}
	_ = os.WriteFile(filepath.Join(binDir, binName), []byte("fake-binary"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "bin", "huddle"), []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "bin", "huddle.cmd"), []byte("@echo off\r\n"), 0o644)
	return src
}

func TestInstallAndUninstallAcrossDarwinLinuxWindows(t *testing.T) {
	cases := []struct {
		name   string
		goos   string
		goarch string
	}{
		{"darwin", "darwin", "arm64"},
		{"linux", "linux", "amd64"},
		{"windows", "windows", "amd64"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := makeFakeSkillSource(t, tc.goos, tc.goarch)
			home := filepath.Join(t.TempDir(), "home")
			_ = os.MkdirAll(home, 0o755)

			env := Env{
				Home:          home,
				GOOS:          tc.goos,
				GOARCH:        tc.goarch,
				LocalAppData:  filepath.Join(home, "AppData", "Local"),
				AppData:       filepath.Join(home, "AppData", "Roaming"),
				XDGConfigHome: filepath.Join(home, ".config"),
				ConfigDir:     filepath.Join(home, ".config", "huddle"),
				RuntimeDir:    filepath.Join(home, "run"),
				RelayDir:      filepath.Join(home, "run", "relay"),
				MCPPort:       47699,
				PATH:          filepath.Join(home, ".local", "bin"),
				ServiceMode:   "none",
				SkillSource:   src,
				Version:       "2.0.0",
				IsolateApps:   true,
				CustomFindCLI: func(kind string) string {
					if kind == "claude" || kind == "codex" || kind == "agy" {
						return "/fake/bin/" + kind
					}
					return ""
				},
				CustomFindHC:    func() (string, error) { return "/fake/bin/hc", nil },
				CustomFindHerdr: func() (string, error) { return "", errors.New("not installed") },
			}

			// Create fake desktop app folders & existing unrelated server entries.
			switch tc.goos {
			case "darwin":
				_ = os.MkdirAll(filepath.Join(home, "Applications", "ChatGPT.app"), 0o755)
				_ = os.MkdirAll(filepath.Dir(env.ClaudeDesktopConfigPath()), 0o755)
			case "linux":
				_ = os.MkdirAll(filepath.Join(home, ".local", "share", "applications"), 0o755)
				_ = os.WriteFile(filepath.Join(home, ".local", "share", "applications", "chatgpt.desktop"), []byte("[Desktop Entry]\n"), 0o644)
				_ = os.MkdirAll(filepath.Dir(env.ClaudeDesktopConfigPath()), 0o755)
			case "windows":
				_ = os.MkdirAll(filepath.Join(env.LocalAppData, "Programs", "ChatGPT"), 0o755)
				_ = os.MkdirAll(filepath.Dir(env.ClaudeDesktopConfigPath()), 0o755)
			}

			// Seed existing unrelated configs to prove preservation.
			_ = os.MkdirAll(filepath.Dir(env.CodexConfigPath()), 0o755)
			_ = os.WriteFile(env.CodexConfigPath(), []byte("[mcp_servers.keepme]\nurl = \"http://localhost:1234\"\n"), 0o644)
			_ = os.WriteFile(env.ClaudeDesktopConfigPath(), []byte("{\"mcpServers\":{\"keepme\":{\"command\":\"echo\"}}}\n"), 0o644)

			// 1. Plan without --yes returns exit 2 and changes nothing.
			var planOut, planErr bytes.Buffer
			if code := RunInstall(env, false, strings.NewReader(""), &planOut, &planErr); code != 2 {
				t.Fatalf("plan exit = %d, want 2\nout:\n%s\nerr:\n%s", code, planOut.String(), planErr.String())
			}
			if dirExists(env.SkillHome()) {
				t.Fatalf("plan mode must not create %s", env.SkillHome())
			}
			if !strings.Contains(planOut.String(), "Skipped (not applicable):") {
				t.Fatalf("expected non-applicable section in plan:\n%s", planOut.String())
			}

			// 2. Apply with --yes.
			var applyOut, applyErr bytes.Buffer
			if code := RunInstall(env, true, strings.NewReader(""), &applyOut, &applyErr); code != 0 {
				t.Fatalf("install --yes exit = %d\nout:\n%s\nerr:\n%s", code, applyOut.String(), applyErr.String())
			}

			// Verify skill copies, binary link/shim, allow rules, codex config, Claude Desktop JSON, service file.
			if !SameTree(src, env.SkillHome()) {
				t.Fatalf("skill home copy does not match source")
			}
			if !SameTree(env.SkillHome(), env.AgySkillPath()) {
				t.Fatalf("agy skill copy missing or stale")
			}
			if !RulePresent(env.ClaudeSettingsPath(), ClaudeRule) {
				t.Fatalf("missing Claude allow rule")
			}
			if !RulePresent(env.AgySettingsPath(), AgyRule) {
				t.Fatalf("missing agy allow rule")
			}
			if env.CodexDaemonOn() {
				t.Fatalf("expected Codex daemon_auto_start = false")
			}
			wantURL, hasTok, _ := env.DesiredMCPURL(true)
			if !hasTok || CodexMCPURL(env.CodexConfigPath()) != wantURL {
				t.Fatalf("codex MCP URL = %q, want %q (hasTok=%v)", CodexMCPURL(env.CodexConfigPath()), wantURL, hasTok)
			}
			gotCmd, gotArgs, ok := ClaudeDesktopMCPConfig(env.ClaudeDesktopConfigPath())
			if !ok || gotCmd != env.TargetBinary() || len(gotArgs) != 1 || gotArgs[0] != "mcp" {
				t.Fatalf("Claude Desktop MCP mismatch: ok=%v cmd=%q args=%v wantBin=%q", ok, gotCmd, gotArgs, env.TargetBinary())
			}

			switch tc.goos {
			case "darwin":
				raw, err := os.ReadFile(LaunchAgentPath(home))
				if err != nil {
					t.Fatalf("missing plist: %v", err)
				}
				plist := string(raw)
				if !strings.Contains(plist, "<key>RunAtLoad</key>") || !strings.Contains(plist, "<key>KeepAlive</key>") || !strings.Contains(plist, env.TargetBinary()) {
					t.Fatalf("unexpected plist:\n%s", plist)
				}
				if !isSymlink(env.LocalBinLink()) || !samePlace(env.LocalBinLink(), env.TargetBinary()) {
					t.Fatalf("expected symlink %s -> %s", env.LocalBinLink(), env.TargetBinary())
				}
			case "linux":
				raw, err := os.ReadFile(SystemdUnitPath(home, env.XDGConfigHome))
				if err != nil {
					t.Fatalf("missing systemd unit: %v", err)
				}
				unit := string(raw)
				if !strings.Contains(unit, "ExecStart="+env.TargetBinary()+" daemon") || !strings.Contains(unit, "WantedBy=default.target") {
					t.Fatalf("unexpected systemd unit:\n%s", unit)
				}
			case "windows":
				raw, err := os.ReadFile(env.LocalBinLink())
				if err != nil {
					t.Fatalf("missing Windows shim: %v", err)
				}
				if !strings.Contains(string(raw), env.TargetBinary()) || !strings.Contains(string(raw), "%*") {
					t.Fatalf("unexpected Windows shim:\n%s", string(raw))
				}
				args := WindowsTaskCreateArgs(env.TargetBinary())
				joined := strings.Join(args, " ")
				if !strings.Contains(joined, "/SC ONLOGON") || !strings.Contains(joined, WindowsTaskName) {
					t.Fatalf("unexpected schtasks args: %v", args)
				}
			}

			// 3. Idempotent re-run reports nothing to do (on Unix where PATH already includes binDir).
			if tc.goos != "windows" {
				var againOut, againErr bytes.Buffer
				if code := RunInstall(env, true, strings.NewReader(""), &againOut, &againErr); code != 0 {
					t.Fatalf("second install exit = %d", code)
				}
				if !strings.Contains(againOut.String(), "nothing to do") {
					t.Fatalf("expected idempotent 'nothing to do', got:\n%s", againOut.String())
				}
			}

			// 4. Uninstall --yes (without --purge) leaves config dir, removes everything else & preserves keepme servers.
			var unOut, unErr bytes.Buffer
			if code := RunUninstall(env, true, false, strings.NewReader(""), &unOut, &unErr); code != 0 {
				t.Fatalf("uninstall exit = %d\nout:\n%s\nerr:\n%s", code, unOut.String(), unErr.String())
			}
			if dirExists(env.SkillHome()) || dirExists(env.AgySkillPath()) || fileExists(env.LocalBinLink()) || isSymlink(env.LocalBinLink()) {
				t.Fatalf("skill/link artifacts survived uninstall")
			}
			if RulePresent(env.ClaudeSettingsPath(), ClaudeRule) || RulePresent(env.AgySettingsPath(), AgyRule) {
				t.Fatalf("allow rules survived uninstall")
			}
			if CodexMCPURL(env.CodexConfigPath()) != "" {
				t.Fatalf("codex MCP entry survived uninstall")
			}
			codexRaw, _ := os.ReadFile(env.CodexConfigPath())
			if tbl, ok, _ := ReadTOMLTable(string(codexRaw), "mcp_servers.keepme"); !ok || tbl["url"] != "http://localhost:1234" {
				t.Fatalf("unrelated codex server damaged during uninstall:\n%s", string(codexRaw))
			}
			if _, _, present := ClaudeDesktopMCPConfig(env.ClaudeDesktopConfigPath()); present {
				t.Fatalf("Claude Desktop MCP entry survived uninstall")
			}
			if !dirExists(env.ConfigDir) {
				t.Fatalf("config dir should remain without --purge")
			}
			if tc.goos != "windows" && fileExists(ServiceFilePath(env)) {
				t.Fatalf("service file survived uninstall")
			}

			// 5. Uninstall --yes --purge removes config dir.
			var purgeOut, purgeErr bytes.Buffer
			if code := RunUninstall(env, true, true, strings.NewReader(""), &purgeOut, &purgeErr); code != 0 {
				t.Fatalf("uninstall --purge exit = %d", code)
			}
			if dirExists(env.ConfigDir) {
				t.Fatalf("config dir survived --purge")
			}
		})
	}
}

func TestShellAndWindowsLaunchers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher test runs on Unix")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	shLauncher := filepath.Join(repoRoot, "huddle", "bin", "huddle")
	cmdLauncher := filepath.Join(repoRoot, "huddle", "bin", "huddle.cmd")

	// Verify Windows launcher checks AMD64 and forwards exit code.
	cmdRaw, err := os.ReadFile(cmdLauncher)
	if err != nil {
		t.Fatalf("read huddle.cmd: %v", err)
	}
	cmdText := string(cmdRaw)
	if !strings.Contains(cmdText, `windows-amd64\huddle.exe`) || !strings.Contains(cmdText, `AMD64`) || !strings.Contains(cmdText, `ERRORLEVEL`) {
		t.Fatalf("huddle.cmd missing expected checks:\n%s", cmdText)
	}

	// Simulate unsupported Intel macOS (Darwin / x86_64) via a stub uname on PATH.
	fakeBin := t.TempDir()
	fakeUname := filepath.Join(fakeBin, "uname")
	script := "#!/bin/sh\nif [ \"$1\" = \"-s\" ]; then echo Darwin; elif [ \"$1\" = \"-m\" ]; then echo x86_64; fi\n"
	if err := os.WriteFile(fakeUname, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(shLauncher, "version")
	cmd.Env = []string{"PATH=" + fakeBin + ":/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected unsupported Intel macOS to fail, output: %s", string(out))
	}
	if !strings.Contains(string(out), "unsupported platform 'darwin/amd64'") {
		t.Fatalf("expected clear unsupported-platform message, got: %s", string(out))
	}
}

func TestDoctorProfilesMatchesSingleFileRule(t *testing.T) {
	skillDir := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	cfgDir := filepath.Join(home, ".config", "huddle")
	_ = os.MkdirAll(cfgDir, 0o755)

	skillTOML := `
[profile.claude]
kind = "claude"
[profile.codex]
kind = "codex"
[profile.kimi]
kind = "kimi"
`
	_ = os.WriteFile(filepath.Join(skillDir, "herdr-plugin.toml"), []byte("version = \"2.0.0\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(skillDir, "agents.toml"), []byte(skillTOML), 0o644)

	env := Env{
		Home:          home,
		GOOS:          "darwin",
		GOARCH:        "arm64",
		ConfigDir:     cfgDir,
		RuntimeDir:    filepath.Join(home, "run"),
		SkillSource:   skillDir,
		Version:       "2.0.0",
		ServiceMode:   "none",
		IsolateApps:   true,
		CustomFindCLI: func(kind string) string { return "/fake/" + kind },
		CustomFindHC:  func() (string, error) { return "/fake/hc", nil },
		CustomFindHerdr: func() (string, error) {
			return "", errors.New("not installed")
		},
	}
	if err := CopyTree(skillDir, env.SkillHome()); err != nil {
		t.Fatal(err)
	}

	// Without user agents.toml, doctor shows the skill's defaults.
	var buf1 bytes.Buffer
	r1 := &doctorReport{w: &buf1}
	checkDoctorInstall(env, r1)
	if !strings.Contains(buf1.String(), "profiles: claude, codex, kimi (") {
		t.Fatalf("expected skill default profiles without user file, got:\n%s", buf1.String())
	}

	// With user agents.toml, doctor shows ONLY the user file's profiles.
	userTOML := `
[profile.claude]
kind = "claude"
[profile.codex-xhigh]
kind = "codex"
`
	userPath := filepath.Join(cfgDir, "agents.toml")
	if err := os.WriteFile(userPath, []byte(userTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf2 bytes.Buffer
	r2 := &doctorReport{w: &buf2}
	checkDoctorInstall(env, r2)
	got := buf2.String()
	wantLine := "profiles: claude, codex-xhigh (" + userPath + ")"
	if !strings.Contains(got, wantLine) {
		t.Fatalf("expected %q in doctor output, got:\n%s", wantLine, got)
	}
	if strings.Contains(got, "kimi") {
		t.Fatalf("removed skill profile kimi leaked into doctor output:\n%s", got)
	}
}

func TestSelftestPlanAndSummary(t *testing.T) {
	dir := t.TempDir()
	allInstalled := func(kind string) string { return "/fake/" + kind }

	// 1. User file with only [profile.claude]: no CLIs named -> claude runs, others SKIP, exit 0.
	p1 := filepath.Join(dir, "claude-only.toml")
	_ = os.WriteFile(p1, []byte("[profile.claude]\nkind = \"claude\"\nargs = []\n"), 0o644)
	cfg1, err := config.LoadFile(p1)
	if err != nil {
		t.Fatal(err)
	}
	targets, code, msg := planSelftest(cfg1, nil, allInstalled)
	if code != 0 || msg != "" {
		t.Fatalf("planSelftest unexpected error: code=%d msg=%q", code, msg)
	}
	if len(targets) != 5 {
		t.Fatalf("expected 5 targets, got %d", len(targets))
	}
	var rows []selftestRow
	for _, tgt := range targets {
		if tgt.Kind == "claude" {
			if tgt.Skip || tgt.Profile != "claude" {
				t.Fatalf("expected claude to run with profile claude, got %+v", tgt)
			}
			rows = append(rows, selftestRow{Kind: tgt.Kind, Profile: tgt.Profile, Passed: true, Took: 5 * time.Second, Detail: "SELFTEST-CLAUDE-OK"})
		} else {
			if !tgt.Skip {
				t.Fatalf("expected %s to be skipped, got %+v", tgt.Kind, tgt)
			}
			rows = append(rows, selftestRow{Kind: tgt.Kind, Skipped: true, Detail: "no profile in agents.toml"})
		}
	}
	var out1 bytes.Buffer
	exit1 := renderSelftestSummary(rows, &out1)
	if exit1 != 0 {
		t.Fatalf("expected exit 0 when all tested pass and others skipped, got %d:\n%s", exit1, out1.String())
	}
	if !strings.Contains(out1.String(), "SKIP") || !strings.Contains(out1.String(), "1/1 passed (4 skipped)") {
		t.Fatalf("unexpected selftest summary:\n%s", out1.String())
	}

	// 2. Explicitly naming a CLI without a profile still fails (exit 1).
	expTargets, expCode, expMsg := planSelftest(cfg1, []string{"kimi"}, allInstalled)
	if expCode != 0 || expMsg != "" || len(expTargets) != 1 {
		t.Fatalf("unexpected plan for explicit kimi: targets=%+v code=%d msg=%q", expTargets, expCode, expMsg)
	}
	if expTargets[0].Skip || expTargets[0].FailMsg == "" {
		t.Fatalf("expected explicit kimi without profile to fail, got %+v", expTargets[0])
	}
	var out2 bytes.Buffer
	exit2 := renderSelftestSummary([]selftestRow{{Kind: "kimi", Passed: false, Detail: expTargets[0].FailMsg}}, &out2)
	if exit2 != 1 || !strings.Contains(out2.String(), "FAIL") || !strings.Contains(out2.String(), "0/1 passed") {
		t.Fatalf("expected explicit kimi fail exit 1, got exit=%d:\n%s", exit2, out2.String())
	}

	// 3. Custom profile names (codex-xhigh, grok-build) are picked when defaults were replaced.
	p2 := filepath.Join(dir, "custom.toml")
	_ = os.WriteFile(p2, []byte("[profile.codex-xhigh]\nkind = \"codex\"\n[profile.grok-build]\nkind = \"grok\"\n"), 0o644)
	cfg2, err := config.LoadFile(p2)
	if err != nil {
		t.Fatal(err)
	}
	customTargets, _, _ := planSelftest(cfg2, nil, allInstalled)
	gotMap := map[string]selftestTarget{}
	for _, tgt := range customTargets {
		gotMap[tgt.Kind] = tgt
	}
	if gotMap["codex"].Profile != "codex-xhigh" || gotMap["grok"].Profile != "grok-build" || !gotMap["kimi"].Skip {
		t.Fatalf("unexpected custom target resolution: %+v", gotMap)
	}
}
