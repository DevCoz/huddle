#[cfg(windows)]
mod shortcut;

use super::{stop_daemon_pid, Env};
use crate::client;
#[cfg(unix)]
use crate::paths;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

pub const LAUNCH_AGENT_LABEL: &str = "com.huddle.daemon";
pub const SYSTEMD_UNIT_NAME: &str = "huddle.service";

pub struct ServiceStatus {
    pub file_path: PathBuf,
    pub file_exists: bool,
    pub file_matches: bool,
    pub loaded: bool,
    pub detail: String,
}

pub fn launch_agent_path(home: &Path) -> PathBuf {
    home.join("Library")
        .join("LaunchAgents")
        .join(format!("{LAUNCH_AGENT_LABEL}.plist"))
}

pub fn systemd_unit_path(home: &Path, xdg_config: &str) -> PathBuf {
    let base = if xdg_config.trim().is_empty() {
        home.join(".config")
    } else {
        PathBuf::from(xdg_config.trim())
    };
    base.join("systemd").join("user").join(SYSTEMD_UNIT_NAME)
}

pub fn service_file_path(env: &Env) -> Option<PathBuf> {
    match env.os.as_str() {
        "darwin" => Some(launch_agent_path(&env.home)),
        "windows" => Some(env.roaming_dir().join(
            "Microsoft/Windows/Start Menu/Programs/Startup/huddle-daemon.lnk",
        )),
        "linux" => Some(systemd_unit_path(&env.home, &env.xdg_config_home)),
        _ => None,
    }
}

pub fn service_path_env(env: &Env) -> String {
    let local_bin = env.home.join(".local").join("bin");
    let kimi_bin = env.home.join(".kimi-code").join("bin");
    let l = local_bin.to_string_lossy();
    let k = kimi_bin.to_string_lossy();
    match env.os.as_str() {
        "darwin" => format!("{l}:{k}:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"),
        "linux" => format!("{l}:{k}:/usr/local/bin:/usr/bin:/bin"),
        _ => env.path_env.clone(),
    }
}

fn xml_escape(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for c in s.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&apos;"),
            _ => out.push(c),
        }
    }
    out
}

fn systemd_quote(s: &str) -> String {
    if !s.contains([' ', '\t', '"', '\\']) {
        return s.to_string();
    }
    let escaped = s.replace('\\', "\\\\").replace('"', "\\\"");
    format!("\"{escaped}\"")
}

pub fn render_launch_agent_plist(binary_path: &Path, log_path: &Path, path_env: &str) -> String {
    let bin = xml_escape(&binary_path.to_string_lossy());
    let log = xml_escape(&log_path.to_string_lossy());
    let pe = xml_escape(path_env);
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n\
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n\
<plist version=\"1.0\">\n\
<dict>\n\
  <key>Label</key>\n\
  <string>{LAUNCH_AGENT_LABEL}</string>\n\
  <key>ProgramArguments</key>\n\
  <array>\n\
    <string>{bin}</string>\n\
    <string>daemon</string>\n\
    <string>--service</string>\n\
  </array>\n\
  <key>RunAtLoad</key>\n\
  <true/>\n\
  <key>KeepAlive</key>\n\
  <true/>\n\
  <key>EnvironmentVariables</key>\n\
  <dict>\n\
    <key>PATH</key>\n\
    <string>{pe}</string>\n\
  </dict>\n\
  <key>StandardOutPath</key>\n\
  <string>{log}</string>\n\
  <key>StandardErrorPath</key>\n\
  <string>{log}</string>\n\
</dict>\n\
</plist>\n"
    )
}

pub fn render_systemd_unit(binary_path: &Path, path_env: &str) -> String {
    let bin = systemd_quote(&binary_path.to_string_lossy());
    let pe = path_env.replace('"', "\\\"");
    format!(
        "[Unit]\n\
Description=huddle coding-agent daemon\n\
After=default.target\n\
\n\
[Service]\n\
Type=simple\n\
ExecStart={bin} daemon --service\n\
Restart=on-failure\n\
RestartSec=2\n\
Environment=\"PATH={pe}\"\n\
\n\
[Install]\n\
WantedBy=default.target\n"
    )
}

pub fn expected_service_text(env: &Env, binary_path: &Path) -> String {
    let path_env = service_path_env(env);
    match env.os.as_str() {
        "darwin" => {
            let log = env.runtime_dir.join("daemon-service.log");
            render_launch_agent_plist(binary_path, &log, &path_env)
        }
        "linux" => render_systemd_unit(binary_path, &path_env),
        _ => String::new(),
    }
}

fn run_cmd_status(bin: &str, args: &[&str]) -> (bool, String) {
    match Command::new(bin).args(args).stdin(Stdio::null()).output() {
        Ok(out) => {
            let mut text = String::from_utf8_lossy(&out.stdout).into_owned();
            if !out.stderr.is_empty() {
                if !text.is_empty() {
                    text.push('\n');
                }
                text.push_str(&String::from_utf8_lossy(&out.stderr));
            }
            (out.status.success(), text.trim().to_string())
        }
        Err(e) => (false, e.to_string()),
    }
}

#[cfg(unix)]
fn launchd_domain() -> String {
    format!("gui/{}", paths::current_uid())
}

pub fn check_service(env: &Env, binary_path: &Path) -> ServiceStatus {
    let file_path = service_file_path(env).unwrap_or_default();
    let mut st = ServiceStatus {
        file_path: file_path.clone(),
        file_exists: false,
        file_matches: false,
        loaded: false,
        detail: String::new(),
    };
    if !file_path.as_os_str().is_empty() {
        st.file_exists = file_path.is_file();
        st.file_matches = match env.os.as_str() {
            #[cfg(windows)]
            "windows" => shortcut::matches(&file_path, &binary_path.with_file_name("huddle-startup.exe")),
            _ => fs::read_to_string(&file_path)
                .is_ok_and(|raw| raw == expected_service_text(env, binary_path)),
        };
    }
    match env.os.as_str() {
        "darwin" => {
            if env.skip_service_control() {
                st.detail = "HUDDLE_SERVICE=none (launchctl skipped)".into();
            } else {
                #[cfg(unix)]
                {
                    let target = format!("{}/{LAUNCH_AGENT_LABEL}", launchd_domain());
                    if run_cmd_status("launchctl", &["print", &target]).0 {
                        st.loaded = true;
                        st.detail = format!("loaded in launchd ({target})");
                    } else {
                        st.detail = "not loaded in launchd".into();
                    }
                }
            }
        }
        "linux" => {
            if env.skip_service_control() {
                st.detail = "HUDDLE_SERVICE=none (systemctl skipped)".into();
            } else {
                let (ok, out) =
                    run_cmd_status("systemctl", &["--user", "is-enabled", SYSTEMD_UNIT_NAME]);
                if ok && out.contains("enabled") {
                    st.loaded = true;
                    st.detail = "enabled in systemd --user".into();
                } else {
                    st.detail = "not enabled in systemd --user".into();
                }
            }
        }
        "windows" => {
            st.loaded = st.file_matches;
            st.detail = "current user Startup folder".into();
        }
        _ => st.detail = "unsupported OS".into(),
    }
    st
}

/// Stops a daemon still running before the service (re)starts: an old version,
/// or one a huddle command started while the service was down. Either would
/// hold the lock and keep the service's daemon from starting.
fn stop_running_daemon(env: &Env) {
    if let Ok(st) = client::probe_daemon_status(&env.runtime_dir) {
        if st.pid > 0 {
            let _ = stop_daemon_pid(st.pid, &env.runtime_dir.join("huddle.sock"));
        }
    }
}

pub fn install_service(env: &Env, binary_path: &Path) -> Result<Option<String>, String> {
    let Some(path) = service_file_path(env) else {
        return Ok(Some("unsupported OS for background service".into()));
    };
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent)
            .map_err(|e| format!("create dir {}: {e}", parent.display()))?;
    }
    match env.os.as_str() {
        #[cfg(windows)]
        "windows" => shortcut::install(&path, &binary_path.with_file_name("huddle-startup.exe"))?,
        _ => {
            let content = expected_service_text(env, binary_path);
            fs::write(&path, content).map_err(|e| format!("write {}: {e}", path.display()))?;
        }
    }

    match env.os.as_str() {
        "darwin" => {
            if env.skip_service_control() {
                return Ok(Some(
                    "wrote plist only (HUDDLE_SERVICE=none; skipped launchctl load)".into(),
                ));
            }
            #[cfg(unix)]
            {
                use std::thread;
                use std::time::{Duration, Instant};
                let domain = launchd_domain();
                let target = format!("{domain}/{LAUNCH_AGENT_LABEL}");
                let _ = run_cmd_status("launchctl", &["bootout", &target]);
                // bootout returns before launchd has removed the job, and a
                // bootstrap before then fails with "5: Input/output error".
                let deadline = Instant::now() + Duration::from_secs(10);
                while Instant::now() < deadline && run_cmd_status("launchctl", &["print", &target]).0 {
                    thread::sleep(Duration::from_millis(200));
                }
                stop_running_daemon(env);
                let plist = path.to_string_lossy();
                let mut tries = 0;
                loop {
                    let (ok, out) = run_cmd_status("launchctl", &["bootstrap", &domain, &plist]);
                    if ok {
                        break;
                    }
                    tries += 1;
                    if tries == 5 {
                        return Err(format!("launchctl bootstrap: {out}"));
                    }
                    thread::sleep(Duration::from_secs(1));
                }
            }
            Ok(None)
        }
        "linux" => {
            if env.skip_service_control() {
                return Ok(Some(
                    "wrote systemd unit only (HUDDLE_SERVICE=none; skipped systemctl)".into(),
                ));
            }
            let (ok, out) = run_cmd_status("systemctl", &["--user", "daemon-reload"]);
            if !ok {
                return Ok(Some(format!(
                    "wrote unit; systemctl --user daemon-reload failed ({out})"
                )));
            }
            stop_running_daemon(env);
            let (ok, out) =
                run_cmd_status("systemctl", &["--user", "enable", "--now", SYSTEMD_UNIT_NAME]);
            if !ok {
                return Ok(Some(format!(
                    "wrote unit; systemctl --user enable --now failed ({out})"
                )));
            }
            // Reload/restart so an already-running old daemon binary is replaced.
            let _ = run_cmd_status("systemctl", &["--user", "restart", SYSTEMD_UNIT_NAME]);
            Ok(None)
        }
        "windows" => {
            if !env.skip_service_control() {
                let (code, out) = super::run_quick_cmd(std::time::Duration::from_secs(15), Some(env), binary_path, &["status"]);
                if code != 0 {
                    return Err(format!("start Windows daemon: {out}"));
                }
            }
            Ok(None)
        }
        _ => Ok(Some("unsupported OS for background service".into())),
    }
}

#[cfg(windows)]
pub(super) fn plan_legacy_startup_removal(env: &Env, plan: &mut super::PlanResult) {
    if env.os != "windows" {
        return;
    }
    let Some(shortcut) = service_file_path(env) else { return };
    let path = shortcut.with_extension("cmd");
    let old = format!("@echo off\r\n\"%USERPROFILE%\\.agents\\skills\\huddle\\bin\\{}\\huddle.exe\" status >nul\r\n", env.platform_dir_name());
    if fs::read_to_string(&path).is_ok_and(|s| s == old) {
        plan.push(format!("remove the previous sign-in script {}", path.display()), super::StepAction::RemoveFile(path));
    }
    let old_exe = shortcut.with_extension("exe");
    let installed = env.target_binary().with_file_name("huddle-startup.exe");
    // Check the previously installed version while planning, before replacing the skill.
    if old_exe.is_file() && fs::read(&old_exe).ok().zip(fs::read(installed).ok())
        .is_some_and(|(old, launcher)| old == launcher)
    {
        plan.push(format!("remove the previous sign-in launcher {}", old_exe.display()), super::StepAction::RemoveFile(old_exe));
    }
}

pub fn uninstall_service(env: &Env) -> Result<Option<String>, String> {
    let Some(path) = service_file_path(env) else {
        return Ok(None);
    };
    match env.os.as_str() {
        "darwin" => {
            if !env.skip_service_control() {
                #[cfg(unix)]
                {
                    let target = format!("{}/{LAUNCH_AGENT_LABEL}", launchd_domain());
                    let _ = run_cmd_status("launchctl", &["bootout", &target]);
                }
            }
            if let Err(e) = fs::remove_file(&path) {
                if e.kind() != std::io::ErrorKind::NotFound {
                    return Err(e.to_string());
                }
            }
            Ok(None)
        }
        "linux" => {
            if !env.skip_service_control() {
                let _ = run_cmd_status(
                    "systemctl",
                    &["--user", "disable", "--now", SYSTEMD_UNIT_NAME],
                );
            }
            if let Err(e) = fs::remove_file(&path) {
                if e.kind() != std::io::ErrorKind::NotFound {
                    return Err(e.to_string());
                }
            }
            if !env.skip_service_control() {
                let _ = run_cmd_status("systemctl", &["--user", "daemon-reload"]);
            }
            Ok(None)
        }
        "windows" => fs::remove_file(path).map(|_| None).map_err(|e| e.to_string()),
        _ => Ok(None),
    }
}
