use std::env;
use std::fs;
use std::path::{Path, PathBuf};

pub const DEFAULT_MCP_PORT: u16 = 47615;

const ENV_CONFIG: &str = "HUDDLE_CONFIG";
const ENV_RUNTIME: &str = "HUDDLE_RUNTIME";
const ENV_RELAY: &str = "HUDDLE_RELAY";
const ENV_MCP_PORT: &str = "HUDDLE_MCP_PORT";
const ENV_SKILL_DIR: &str = "HUDDLE_SKILL_DIR";

pub fn home_dir() -> Result<PathBuf, String> {
    #[cfg(unix)]
    {
        if let Some(h) = env::var_os("HOME") {
            if !h.is_empty() {
                return Ok(PathBuf::from(h));
            }
        }
        Err("HOME is not set".into())
    }
    #[cfg(windows)]
    {
        if let Some(h) = env::var_os("USERPROFILE") {
            if !h.is_empty() {
                return Ok(PathBuf::from(h));
            }
        }
        Err("USERPROFILE is not set".into())
    }
}

#[cfg(unix)]
pub fn current_uid() -> u32 {
    extern "C" {
        fn getuid() -> u32;
    }
    unsafe { getuid() }
}

fn non_empty_env(key: &str) -> Option<String> {
    env::var(key)
        .ok()
        .map(|v| v.trim().to_string())
        .filter(|v| !v.is_empty())
}

pub fn config_dir() -> Result<PathBuf, String> {
    if let Some(v) = non_empty_env(ENV_CONFIG) {
        return Ok(PathBuf::from(v));
    }
    #[cfg(unix)]
    {
        Ok(home_dir()?.join(".config").join("huddle"))
    }
    #[cfg(windows)]
    {
        if let Some(app) = non_empty_env("APPDATA") {
            return Ok(PathBuf::from(app).join("huddle"));
        }
        Ok(home_dir()?.join("AppData").join("Roaming").join("huddle"))
    }
}

pub fn runtime_dir() -> Result<PathBuf, String> {
    if let Some(v) = non_empty_env(ENV_RUNTIME) {
        return Ok(PathBuf::from(v));
    }
    #[cfg(unix)]
    {
        if let Some(xdg) = non_empty_env("XDG_RUNTIME_DIR") {
            return Ok(PathBuf::from(xdg).join("huddle"));
        }
        Ok(PathBuf::from(format!("/tmp/huddle-{}", current_uid())))
    }
    #[cfg(windows)]
    {
        if let Some(local) = non_empty_env("LOCALAPPDATA") {
            return Ok(PathBuf::from(local).join("huddle").join("run"));
        }
        Ok(env::temp_dir().join("huddle").join("run"))
    }
}

pub fn relay_dir() -> Result<PathBuf, String> {
    if let Some(v) = non_empty_env(ENV_RELAY) {
        return Ok(PathBuf::from(v));
    }
    #[cfg(unix)]
    {
        Ok(PathBuf::from(format!("/tmp/huddle-{}/relay", current_uid())))
    }
    #[cfg(windows)]
    {
        Ok(env::temp_dir().join("huddle").join("relay"))
    }
}

fn ensure_private_dir(dir: &Path) -> Result<(), String> {
    fs::create_dir_all(dir).map_err(|e| format!("create dir {}: {e}", dir.display()))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(dir, fs::Permissions::from_mode(0o700))
            .map_err(|e| format!("chmod 0700 {}: {e}", dir.display()))?;
    }
    Ok(())
}

pub fn ensure_config_dir() -> Result<PathBuf, String> {
    let dir = config_dir()?;
    ensure_private_dir(&dir)?;
    Ok(dir)
}

pub fn ensure_runtime_dir() -> Result<PathBuf, String> {
    let dir = runtime_dir()?;
    ensure_private_dir(&dir)?;
    Ok(dir)
}

pub fn ensure_relay_dir() -> Result<PathBuf, String> {
    let dir = relay_dir()?;
    ensure_private_dir(&dir)?;
    Ok(dir)
}

pub fn token_path() -> Result<PathBuf, String> {
    Ok(config_dir()?.join("mcp-token"))
}

pub fn mains_path() -> Result<PathBuf, String> {
    Ok(config_dir()?.join("mains.json"))
}

pub fn socket_path() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("huddle.sock"))
}

pub fn lock_path() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("daemon.lock"))
}

pub fn log_path() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("daemon.log"))
}

pub fn deliveries_path() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("deliveries.json"))
}

pub fn questions_dir() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("questions"))
}

pub fn turns_dir() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("turns"))
}

pub fn results_dir() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("results"))
}

pub fn ops_dir() -> Result<PathBuf, String> {
    Ok(runtime_dir()?.join("ops"))
}

pub fn agent_key(agent_id: &str) -> String {
    agent_id.replace('/', "~")
}

pub fn mcp_port() -> Result<u16, String> {
    match non_empty_env(ENV_MCP_PORT) {
        None => Ok(DEFAULT_MCP_PORT),
        Some(raw) => match raw.parse::<u16>() {
            Ok(p) if p >= 1 => Ok(p),
            _ => Err(format!(
                "invalid {ENV_MCP_PORT}={raw:?}: must be an integer between 1 and 65535"
            )),
        },
    }
}

/// Returns the huddle skill directory containing `agents.json`.
pub fn skill_dir() -> Option<PathBuf> {
    if let Some(v) = non_empty_env(ENV_SKILL_DIR) {
        return Some(PathBuf::from(v));
    }
    let mut candidates: Vec<PathBuf> = Vec::with_capacity(10);
    if let Ok(exe) = env::current_exe() {
        let resolved = fs::canonicalize(&exe).unwrap_or(exe);
        if let Some(exe_dir) = resolved.parent() {
            // <skill>/bin/<os>-<arch>/huddle -> <skill>
            if let Some(p) = exe_dir.parent().and_then(|p| p.parent()) {
                candidates.push(p.to_path_buf());
                // target/release/huddle -> <repo>/huddle
                candidates.push(p.join("huddle"));
            }
            // <repo>/dist/bin/<os>-<arch>/huddle or target/<triple>/release/huddle -> <repo>/huddle
            if let Some(p) = exe_dir
                .parent()
                .and_then(|p| p.parent())
                .and_then(|p| p.parent())
            {
                candidates.push(p.join("huddle"));
            }
            // <skill>/bin/huddle -> <skill>
            if let Some(p) = exe_dir.parent() {
                candidates.push(p.to_path_buf());
            }
            candidates.push(exe_dir.to_path_buf());
        }
    }
    if let Ok(wd) = env::current_dir() {
        candidates.push(wd.join("huddle"));
        candidates.push(wd);
    }
    for dir in candidates {
        if dir.join("agents.json").is_file() {
            return Some(dir);
        }
    }
    None
}
