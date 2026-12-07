use super::service;
use super::{
    claude_desktop_mcp_config, codex_mcp_url, first_line, is_symlink, non_empty, path_contains_dir,
    rule_present, run_quick_cmd, same_place, same_tree, version_of, Env, AGY_RULE, CLAUDE_RULE,
};
use crate::client;
use crate::config;
use std::io::Write;
use std::time::Duration;

const VERIFIED_VERSIONS: &[(&str, &str)] = &[
    ("hc", "0.1.22"),
    ("herdr", "0.9.5"),
    ("claude", "2.1.332"),
    ("codex", "0.172.0"),
    ("kimi", "2.7.3"),
    ("grok", "1.0.92"),
    ("agy", "1.5.18"),
];

fn verified_version(name: &str) -> &'static str {
    VERIFIED_VERSIONS
        .iter()
        .find(|&&(k, _)| k == name)
        .map(|&(_, v)| v)
        .unwrap_or("")
}

pub fn extract_semver(out: &str) -> String {
    let bytes = out.as_bytes();
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i].is_ascii_digit() {
            let start = i;
            let mut dots = 0;
            let mut seg_digits = 0;
            let mut j = i;
            while j < bytes.len() {
                if bytes[j].is_ascii_digit() {
                    seg_digits += 1;
                    j += 1;
                } else if bytes[j] == b'.' && seg_digits > 0 && dots < 2 {
                    dots += 1;
                    seg_digits = 0;
                    j += 1;
                } else {
                    break;
                }
            }
            if dots == 2 && seg_digits > 0 {
                return out[start..j].to_string();
            }
            i = j;
        } else {
            i += 1;
        }
    }
    "?".to_string()
}

struct Report<'a> {
    w: &'a mut dyn Write,
    failed: usize,
}

impl<'a> Report<'a> {
    #[inline(never)]
    fn line(&mut self, status: &str, what: &str, hint: &str) {
        let mark = match status {
            "ok" => "✓",
            "warn" => "!",
            "fail" => {
                self.failed += 1;
                "✗"
            }
            _ => "·",
        };
        let _ = writeln!(self.w, "  {mark} {what}");
        if !hint.is_empty() {
            let _ = writeln!(self.w, "      → {hint}");
        }
    }

    #[inline(never)]
    fn check(&mut self, ok: bool, what: &str, fix: &str) {
        self.line(if ok { "ok" } else { "fail" }, what, if ok { "" } else { fix });
    }
}

pub fn run_doctor(env: &Env, stdout: &mut dyn Write) -> i32 {
    let mut r = Report {
        w: stdout,
        failed: 0,
    };
    check_install(env, &mut r);
    check_daemon(env, &mut r);
    check_backends(env, &mut r);
    check_clis(env, &mut r);

    if r.failed == 0 {
        let _ = writeln!(r.w, "\nall checks passed");
        0
    } else {
        let _ = writeln!(r.w, "\n{} problem(s) found", r.failed);
        1
    }
}

fn check_install(env: &Env, r: &mut Report<'_>) {
    let src_disp = env
        .skill_source
        .as_ref()
        .map(|p| p.to_string_lossy().into_owned())
        .unwrap_or_else(|| "(skill folder not found)".into());
    let _ = writeln!(r.w, "install (huddle {}, {src_disp})", env.version);

    let fix = "huddle install --yes";
    let home = env.skill_home();
    if !home.is_dir() {
        let hint = env
            .skill_source
            .as_ref()
            .map(|s| format!("{} install --yes", env.launcher_in(s).display()))
            .unwrap_or_else(|| fix.into());
        r.line(
            "fail",
            &format!("not installed ({} is missing)", home.display()),
            &hint,
        );
        return;
    }

    if let Some(newer) = env.other_newer_copy(&home) {
        r.line(
            "fail",
            &format!(
                "{} holds a newer huddle ({}) than the installed one ({})",
                newer.display(),
                version_of(&newer),
                version_of(&home)
            ),
            &format!("{} install --yes", env.launcher_in(&newer).display()),
        );
    } else {
        let current = match env.skill_source.as_ref() {
            None => true,
            Some(src) => same_place(src, &home) || env.skill_copy_matches(src, &home),
        };
        if current {
            let v = version_of(&home);
            r.line(
                "ok",
                &format!("installed copy {} (v{})", home.display(), non_empty(&v, &env.version)),
                "",
            );
        } else if let Some(src) = env.skill_source.as_ref() {
            r.line(
                "warn",
                &format!(
                    "installed copy {} differs from this folder ({})",
                    home.display(),
                    src.display()
                ),
                &format!(
                    "{} install --yes, if this folder is newer",
                    env.launcher_in(src).display()
                ),
            );
        }
    }

    let target_bin = env.target_binary();
    let link_path = env.local_bin_link();
    let linked = if env.os == "windows" {
        target_bin.is_file()
    } else {
        is_symlink(&link_path) && same_place(&link_path, &target_bin)
    };
    r.check(
        linked,
        &if env.os == "windows" {
            format!("installed executable {}", target_bin.display())
        } else {
            format!("{} -> {}", link_path.display(), target_bin.display())
        },
        fix,
    );
    if let Some(link_dir) = link_path.parent() {
        let on_path = path_contains_dir(&env.path_env, link_dir);
        r.line(
            if on_path { "ok" } else { "fail" },
            &format!(
                "{} {}",
                link_dir.display(),
                if on_path { "on PATH" } else { "not on PATH" }
            ),
            if on_path {
                ""
            } else if env.os == "windows" {
                "run huddle install, then reopen Herdr and your terminal to pick up the user Path"
            } else {
                r#"add to shell profile: export PATH="$HOME/.local/bin:$PATH""#
            },
        );
    }

    for sc in env.skill_copies() {
        if sc.is_link {
            let ok = (is_symlink(&sc.path) && same_place(&sc.path, &home))
                || env.claude_copy_owned_elsewhere();
            r.check(
                ok,
                &format!("{} reads the skill ({})", sc.cli, sc.path.display()),
                fix,
            );
        } else {
            let ok = same_tree(&home, &sc.path);
            r.check(
                ok,
                &format!(
                    "{} reads a current copy of the skill ({})",
                    sc.cli,
                    sc.path.display()
                ),
                fix,
            );
        }
    }

    // Legacy agents.toml note (when agents.toml exists without agents.json).
    if let Some(notice) = config::legacy_toml_notice_in(&env.config_dir) {
        r.line("warn", &notice, "");
    }

    // agents.json validation (user file alone if present, else skill defaults).
    let skill_cfg_dir = match env.skill_source.as_ref() {
        Some(s) if s.join("agents.json").is_file() => s.as_path(),
        _ => home.as_path(),
    };
    match config::load_from(Some(skill_cfg_dir), Some(&env.config_dir)) {
        Err(err) => {
            let target = config::resolve_path(Some(skill_cfg_dir), Some(&env.config_dir))
                .unwrap_or_else(|| env.config_dir.join("agents.json"));
            r.line(
                "fail",
                &format!("agents.json does not load: {err}"),
                &format!("fix {}", target.display()),
            );
        }
        Ok(cfg) => {
            let mut avail = Vec::new();
            for name in &cfg.profile_order {
                if let Some(p) = cfg.profiles.get(name) {
                    if env.cli_installed(&p.kind) {
                        avail.push(name.as_str());
                    }
                }
            }
            let joined = avail.join(", ");
            r.line(
                "ok",
                &format!(
                    "profiles: {} ({})",
                    non_empty(&joined, "none"),
                    cfg.source.display()
                ),
                "",
            );
        }
    }

    // herdr integrations & plugin (only when herdr is installed).
    if let Some(herdr_bin) = env.find_herdr() {
        let missing = env.missing_herdr_integrations(&herdr_bin);
        if missing.is_empty() {
            r.line("ok", "herdr integrations for your CLIs", "");
        } else {
            r.line(
                "fail",
                &format!("herdr integrations missing for: {}", missing.join(", ")),
                fix,
            );
        }
        let linked = env.herdr_plugin_linked(&herdr_bin);
        r.check(linked, "herdr plugin huddle linked to installed copy", fix);
    }

    // Codex shared daemon & allow rules.
    if env.cli_installed("codex") {
        let on = env.codex_daemon_on() || env.codex_daemon_running();
        r.check(
            !on,
            if !on {
                "Codex runs each session in its own terminal"
            } else {
                "Codex runs sessions in its shared background server"
            },
            fix,
        );
    }
    if env.cli_installed("claude") {
        let p = env.claude_settings_path();
        let ok = rule_present(&p, CLAUDE_RULE);
        r.check(
            ok,
            &format!("permission rule {CLAUDE_RULE} ({})", p.display()),
            fix,
        );
    }
    if env.cli_installed("agy") {
        let p = env.agy_settings_path();
        let ok = rule_present(&p, AGY_RULE);
        r.check(
            ok,
            &format!("permission rule {AGY_RULE} ({})", p.display()),
            fix,
        );
    }

    // Desktop MCP entries.
    if env.chatgpt_desktop_installed() {
        let codex_cfg = env.codex_config_path();
        let (want_url, has_tok) = env.desired_mcp_url(true).unwrap_or_default();
        let cur_url = codex_mcp_url(&codex_cfg);
        if has_tok && cur_url == want_url {
            r.line(
                "ok",
                &format!(
                    "ChatGPT desktop MCP ([mcp_servers.huddle] in {} points at current token)",
                    codex_cfg.display()
                ),
                "",
            );
        } else if cur_url.is_empty() {
            r.line(
                "fail",
                &format!(
                    "ChatGPT desktop MCP ([mcp_servers.huddle]) missing in {}",
                    codex_cfg.display()
                ),
                fix,
            );
        } else {
            r.line(
                "fail",
                &format!(
                    "ChatGPT desktop MCP URL in {} does not match current token/port",
                    codex_cfg.display()
                ),
                fix,
            );
        }
    } else {
        r.line("info", "ChatGPT desktop: not installed", "");
    }

    if env.claude_desktop_installed() {
        let cfg_path = env.claude_desktop_config_path();
        let target_str = target_bin.to_string_lossy();
        match claude_desktop_mcp_config(&cfg_path) {
            Some((cmd, args)) if cmd == target_str && args.len() == 1 && args[0] == "mcp" => {
                r.line(
                    "ok",
                    &format!("Claude Desktop MCP (mcpServers.huddle -> {cmd} mcp)"),
                    "",
                );
            }
            None => {
                r.line(
                    "fail",
                    &format!(
                        "Claude Desktop MCP (mcpServers.huddle) missing in {}",
                        cfg_path.display()
                    ),
                    fix,
                );
            }
            Some((cmd, args)) => {
                r.line(
                    "fail",
                    &format!(
                        "Claude Desktop MCP points to {cmd:?} [{}] (expected {target_str:?} [mcp])",
                        args.join(" ")
                    ),
                    fix,
                );
            }
        }
    } else {
        r.line("info", "Claude Desktop: not installed", "");
    }
}

fn check_daemon(env: &Env, r: &mut Report<'_>) {
    let _ = writeln!(r.w, "daemon & service");
    let target_bin = env.target_binary();
    let svc = service::check_service(env, &target_bin);
    if env.skip_service_control() {
        if !svc.file_path.as_os_str().is_empty() {
            if svc.file_exists && svc.file_matches {
                r.line(
                    "ok",
                    &format!(
                        "daemon service file {} ({})",
                        svc.file_path.display(),
                        svc.detail
                    ),
                    "",
                );
            } else if svc.file_exists {
                r.line(
                    "fail",
                    &format!(
                        "daemon service file {} does not match current binary",
                        svc.file_path.display()
                    ),
                    "huddle install --yes",
                );
            } else {
                r.line(
                    "fail",
                    &format!("daemon service file {} is missing", svc.file_path.display()),
                    "huddle install --yes",
                );
            }
        } else {
            r.line("info", &format!("daemon service: {}", svc.detail), "");
        }
    } else if svc.file_matches && svc.loaded {
        r.line(
            "ok",
            &format!("daemon service registered ({})", svc.detail),
            "",
        );
    } else {
        r.line(
            "fail",
            &format!("daemon service not registered or outdated ({})", svc.detail),
            "huddle install --yes",
        );
    }

    match client::probe_daemon_status(&env.runtime_dir) {
        Err(_) => {
            if env.skip_service_control() {
                r.line(
                    "info",
                    "daemon not running (HUDDLE_SERVICE=none)",
                    "huddle status (starts daemon)",
                );
            } else {
                r.line(
                    "fail",
                    "daemon not running",
                    "huddle status (starts daemon) or huddle install --yes",
                );
            }
        }
        Ok(st) => {
            if st.version == env.version {
                r.line(
                    "ok",
                    &format!(
                        "daemon running (pid {}, version {}, mcp {})",
                        st.pid, st.version, st.mcp_url
                    ),
                    "",
                );
            } else {
                r.line(
                    "fail",
                    &format!(
                        "daemon running version {}, binary is {} (pid {})",
                        st.version, env.version, st.pid
                    ),
                    &format!("restart daemon: kill {} && huddle status", st.pid),
                );
            }
        }
    }
}

fn check_tool_version(
    r: &mut Report<'_>,
    name: &str,
    bin: &std::path::Path,
    show_path: bool,
    timeout_secs: u64,
    hint: &str,
) {
    let (_, out) = run_quick_cmd(Duration::from_secs(timeout_secs), None, bin, &["--version"]);
    let ver = extract_semver(&out);
    let expected = verified_version(name);
    if ver == expected {
        if show_path {
            r.line("ok", &format!("{name} {ver} ({})", bin.display()), "");
        } else {
            r.line("ok", &format!("{name} {ver}"), "");
        }
    } else if show_path {
        r.line("warn", &format!("{name} {ver} (tested with {expected})"), hint);
    } else {
        r.line(
            "warn",
            &format!("{name} {ver} (huddle was tested with {expected})"),
            hint,
        );
    }
}

fn check_backends(env: &Env, r: &mut Report<'_>) {
    let _ = writeln!(r.w, "backends");
    let mut any_backend = false;

    if let Some(hc_bin) = env.find_hc() {
        any_backend = true;
        check_tool_version(r, "hc", &hc_bin, true, 10, "huddle selftest");
        let (code, ls_out) =
            run_quick_cmd(Duration::from_secs(10), None, &hc_bin, &["ls", "--json"]);
        if code == 0 {
            r.line("ok", "hc reachable (herdr-core responding)", "");
        } else {
            r.line(
                "fail",
                &format!("hc not reachable ({})", first_line(&ls_out)),
                "open herdr-app so herdr-core is running",
            );
        }
    } else {
        r.line("info", "hc (herdr-app): not installed", "");
    }

    if let Some(herdr_bin) = env.find_herdr() {
        any_backend = true;
        check_tool_version(
            r,
            "herdr",
            &herdr_bin,
            true,
            10,
            "huddle selftest --backend herdr",
        );
        let sess = std::env::var("HUDDLE_HERDR_SESSION")
            .ok()
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| "default".to_string());
        let (code, ws_out) = run_quick_cmd(
            Duration::from_secs(10),
            Some(env),
            &herdr_bin,
            &["--session", &sess, "workspace", "list"],
        );
        if code == 0 {
            r.line("ok", &format!("herdr session {sess:?} reachable"), "");
        } else if ws_out.contains("server_not_running")
            || ws_out.to_ascii_lowercase().contains("not running")
        {
            r.line(
                "info",
                &format!("herdr session {sess:?} not running"),
                "start herdr if you want to use the herdr backend",
            );
        } else {
            r.line(
                "warn",
                &format!(
                    "herdr session {sess:?} check failed: {}",
                    first_line(&ws_out)
                ),
                "",
            );
        }
    } else {
        r.line("info", "herdr: not installed (optional when hc is present)", "");
    }

    if !any_backend {
        r.line(
            "fail",
            "no terminal backend installed (neither hc nor herdr found)",
            "install herdr-app (hc) or herdr",
        );
    }
}

fn check_clis(env: &Env, r: &mut Report<'_>) {
    let _ = writeln!(r.w, "CLIs");
    for &kind in config::KINDS {
        let Some(bin) = env.find_cli(kind) else {
            r.line("info", &format!("{kind}: not installed"), "");
            continue;
        };
        check_tool_version(r, kind, &bin, false, 15, &format!("huddle selftest {kind}"));
    }

    check_cli_login(env, r, "codex", "Codex", &["login", "status"], "codex login", 15);
    check_cli_login(env, r, "grok", "Grok", &["models"], "grok login", 25);
    r.line(
        "info",
        "Claude, Kimi and agy logins cannot be checked without starting a session; huddle selftest does",
        "",
    );
}

fn check_cli_login(
    env: &Env,
    r: &mut Report<'_>,
    kind: &str,
    label: &str,
    args: &[&str],
    fix: &str,
    timeout_secs: u64,
) {
    let Some(bin) = env.find_cli(kind) else {
        return;
    };
    let (code, out) = run_quick_cmd(Duration::from_secs(timeout_secs), None, &bin, args);
    let ok = code == 0 && out.to_ascii_lowercase().contains("logged in");
    let first = first_line(&out);
    r.check(
        ok,
        &format!("{label} login: {}", non_empty(&first, "?")),
        fix,
    );
}
