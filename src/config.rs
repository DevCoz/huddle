use crate::ipc::ProfileDto;
use crate::paths;
use serde::de::{self, Deserializer, MapAccess, Visitor};
use serde::Deserialize;
use std::collections::BTreeMap;
use std::env;
use std::fmt;
use std::fs;
use std::path::{Path, PathBuf};

pub const KINDS: &[&str] = &["claude", "codex", "kimi", "grok", "agy"];
pub const DEFAULT_MAX_CHILDREN: i64 = 4;
pub const DEFAULT_MAX_SUBAGENTS: i64 = 10;

#[derive(Clone, PartialEq, Eq)]
#[cfg_attr(test, derive(Debug))]
pub struct Profile {
    pub name: String,
    pub kind: String,
    pub args: Vec<String>,
    pub after_start: Vec<String>,
    pub use_note: String,
}

impl Profile {
    pub fn to_dto(&self) -> ProfileDto {
        ProfileDto {
            name: self.name.clone(),
            kind: self.kind.clone(),
            args: self.args.clone(),
            after_start: self.after_start.clone(),
            r#use: self.use_note.clone(),
        }
    }
}

#[derive(Clone, PartialEq, Eq)]
#[cfg_attr(test, derive(Debug))]
pub struct Limits {
    pub max_children: i64,
    pub max_subagents: i64,
}

#[derive(Clone)]
#[cfg_attr(test, derive(Debug))]
pub struct Config {
    pub profiles: BTreeMap<String, Profile>,
    pub profile_order: Vec<String>,
    #[allow(dead_code)]
    pub mains: BTreeMap<String, Profile>,
    #[allow(dead_code)]
    pub limits: Limits,
    #[allow(dead_code)]
    pub source: PathBuf,
}

#[derive(Default)]
struct RawProfile {
    kind: Option<String>,
    args: Option<Vec<String>>,
    after_start: Option<Vec<String>>,
    use_note: Option<String>,
}

impl<'de> Deserialize<'de> for RawProfile {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        struct RawProfileVisitor;
        impl<'de> Visitor<'de> for RawProfileVisitor {
            type Value = RawProfile;
            fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
                f.write_str("a profile table")
            }
            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
                let mut out = RawProfile::default();
                while let Some(key) = map.next_key::<String>()? {
                    match key.as_str() {
                        "kind" => out.kind = Some(map.next_value()?),
                        "args" => out.args = Some(map.next_value()?),
                        "after_start" => out.after_start = Some(map.next_value()?),
                        "use" => out.use_note = Some(map.next_value()?),
                        _ => {
                            let _: de::IgnoredAny = map.next_value()?;
                        }
                    }
                }
                Ok(out)
            }
        }
        deserializer.deserialize_map(RawProfileVisitor)
    }
}

struct OrderedProfiles(Vec<(String, RawProfile)>);

impl<'de> Deserialize<'de> for OrderedProfiles {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        struct OrderedVisitor;
        impl<'de> Visitor<'de> for OrderedVisitor {
            type Value = OrderedProfiles;
            fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
                f.write_str("a table of profiles")
            }
            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
                let mut items = Vec::new();
                while let Some((k, v)) = map.next_entry::<String, RawProfile>()? {
                    items.push((k, v));
                }
                Ok(OrderedProfiles(items))
            }
        }
        deserializer.deserialize_map(OrderedVisitor)
    }
}

#[derive(Default)]
struct RawAgentsFile {
    limits: BTreeMap<String, i64>,
    main: Vec<(String, RawProfile)>,
    profile: Vec<(String, RawProfile)>,
}

impl<'de> Deserialize<'de> for RawAgentsFile {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        struct RootVisitor;
        impl<'de> Visitor<'de> for RootVisitor {
            type Value = RawAgentsFile;
            fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
                f.write_str("an agents.toml root table")
            }
            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
                let mut out = RawAgentsFile::default();
                while let Some(key) = map.next_key::<String>()? {
                    match key.as_str() {
                        "limits" => out.limits = map.next_value()?,
                        "main" => {
                            let OrderedProfiles(v) = map.next_value()?;
                            out.main = v;
                        }
                        "profile" => {
                            let OrderedProfiles(v) = map.next_value()?;
                            out.profile = v;
                        }
                        _ => {
                            let _: de::IgnoredAny = map.next_value()?;
                        }
                    }
                }
                Ok(out)
            }
        }
        deserializer.deserialize_map(RootVisitor)
    }
}

/// Returns `<config_dir>/agents.toml` when that file exists, otherwise
/// `<skill_dir>/agents.toml` when present, or `None` if neither exists.
pub fn resolve_path(skill_dir: Option<&Path>, config_dir: Option<&Path>) -> Option<PathBuf> {
    if let Some(dir) = config_dir {
        let p = dir.join("agents.toml");
        if p.is_file() {
            return Some(p);
        }
    }
    if let Some(dir) = skill_dir {
        let p = dir.join("agents.toml");
        if p.is_file() {
            return Some(p);
        }
    }
    None
}

/// Loads `<config>/agents.toml` as the whole config when it exists, falling back
/// to `<skill>/agents.toml` only when there is no user file.
pub fn load() -> Result<Config, String> {
    let cfg_dir = paths::config_dir()?;
    let skill = paths::skill_dir();
    load_from(skill.as_deref(), Some(cfg_dir.as_path()))
}

pub fn load_from(skill_dir: Option<&Path>, config_dir: Option<&Path>) -> Result<Config, String> {
    let path = resolve_path(skill_dir, config_dir).ok_or_else(|| {
        "agents.toml not found (set HUDDLE_SKILL_DIR or create <config>/agents.toml)".to_string()
    })?;
    load_file(&path)
}

pub fn load_file(path: &Path) -> Result<Config, String> {
    let raw_text =
        fs::read_to_string(path).map_err(|e| format!("read {}: {e}", path.display()))?;
    let raw: RawAgentsFile =
        basic_toml::from_str(&raw_text).map_err(|e| format!("parse {}: {e}", path.display()))?;

    let mut limits = Limits {
        max_children: DEFAULT_MAX_CHILDREN,
        max_subagents: DEFAULT_MAX_SUBAGENTS,
    };
    if let Some(&v) = raw.limits.get("max_children") {
        limits.max_children = v;
    }
    if let Some(&v) = raw.limits.get("max_subagents") {
        limits.max_subagents = v;
    }

    let mut mains = BTreeMap::new();
    for &k in KINDS {
        mains.insert(
            k.to_string(),
            Profile {
                name: format!("main.{k}"),
                kind: k.to_string(),
                args: Vec::new(),
                after_start: Vec::new(),
                use_note: String::new(),
            },
        );
    }

    for (kind, rp) in raw.main {
        if !KINDS.contains(&kind.as_str()) {
            return Err(format!(
                "{}: main.{kind}: kind must be one of {}",
                path.display(),
                KINDS.join(", ")
            ));
        }
        if let Some(p) = mains.get_mut(&kind) {
            if let Some(args) = rp.args {
                p.args = args;
            }
            if let Some(after) = rp.after_start {
                p.after_start = after;
            }
            if let Some(u) = rp.use_note {
                let t = u.trim();
                if !t.is_empty() {
                    p.use_note = t.to_string();
                }
            }
        }
    }

    let mut profiles = BTreeMap::new();
    let mut profile_order = Vec::new();
    for (name, rp) in raw.profile {
        let kind = rp.kind.unwrap_or_default();
        if !KINDS.contains(&kind.as_str()) {
            return Err(format!(
                "{}: profile {name:?}: kind must be one of {}",
                path.display(),
                KINDS.join(", ")
            ));
        }
        profile_order.push(name.clone());
        profiles.insert(
            name.clone(),
            Profile {
                name,
                kind,
                args: rp.args.unwrap_or_default(),
                after_start: rp.after_start.unwrap_or_default(),
                use_note: rp.use_note.unwrap_or_default().trim().to_string(),
            },
        );
    }

    Ok(Config {
        profiles,
        profile_order,
        mains,
        limits,
        source: path.to_path_buf(),
    })
}

/// Locates the executable for one of the five CLI kinds on PATH or known user install dirs.
pub fn find_cli(kind: &str) -> Option<PathBuf> {
    if let Some(found) = look_path(kind) {
        return Some(found);
    }
    let bin_name = if cfg!(windows) {
        format!("{kind}.exe")
    } else {
        kind.to_string()
    };
    let mut candidates = Vec::new();
    if let Ok(home) = paths::home_dir() {
        if kind == "kimi" {
            candidates.push(home.join(".kimi-code").join("bin").join(&bin_name));
        }
        candidates.push(home.join(".local").join("bin").join(&bin_name));
    }
    if cfg!(target_os = "macos") {
        candidates.push(PathBuf::from("/opt/homebrew/bin").join(&bin_name));
    }
    for c in candidates {
        if c.is_file() {
            return Some(c);
        }
    }
    None
}

pub fn look_path(name: &str) -> Option<PathBuf> {
    let path_var = env::var_os("PATH")?;
    let bin_name = if cfg!(windows) && !name.ends_with(".exe") {
        format!("{name}.exe")
    } else {
        name.to_string()
    };
    for dir in env::split_paths(&path_var) {
        if dir.as_os_str().is_empty() {
            continue;
        }
        let cand = dir.join(&bin_name);
        if is_executable(&cand) {
            return Some(cand);
        }
    }
    None
}

fn is_executable(path: &Path) -> bool {
    let Ok(meta) = fs::metadata(path) else {
        return false;
    };
    if !meta.is_file() {
        return false;
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        meta.permissions().mode() & 0o111 != 0
    }
    #[cfg(not(unix))]
    {
        true
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::util::random_hex;

    fn temp_dir(tag: &str) -> PathBuf {
        let d = env::temp_dir().join(format!("huddle-cfg-{tag}-{}", random_hex(4)));
        fs::create_dir_all(&d).unwrap();
        d
    }

    #[test]
    fn user_file_is_whole_config_with_builtin_fallbacks() {
        let skill = temp_dir("skill");
        let cfg_dir = temp_dir("user");

        fs::write(
            skill.join("agents.toml"),
            r#"
[limits]
max_children = 6
max_subagents = 12

[main.grok]
args = ["--allow", "Bash(huddle *)"]

[profile.claude]
kind = "claude"
args = ["--permission-mode", "auto"]
use = "skill claude"

[profile.kimi]
kind = "kimi"
args = ["-y"]
use = "skill kimi"
"#,
        )
        .unwrap();

        // Without user file -> skill defaults load.
        let fallback = load_from(Some(&skill), Some(&cfg_dir)).unwrap();
        assert_eq!(fallback.source, skill.join("agents.toml"));
        assert_eq!(fallback.profile_order, vec!["claude", "kimi"]);
        assert_eq!(fallback.limits.max_children, 6);

        // With user file -> user file is the whole config; skill profiles/limits/mains do not bleed through.
        let user_path = cfg_dir.join("agents.toml");
        fs::write(
            &user_path,
            r#"
[main.claude]
args = ["--model", "sonnet"]

[profile.codex-xhigh]
kind = "codex"
args = ["--no-alt-screen"]
use = "user codex"

[profile.claude]
kind = "claude"
args = ["--permission-mode", "auto"]
use = "user claude"
"#,
        )
        .unwrap();

        let user = load_from(Some(&skill), Some(&cfg_dir)).unwrap();
        assert_eq!(user.source, user_path);
        // Preserves file definition order!
        assert_eq!(user.profile_order, vec!["codex-xhigh", "claude"]);
        assert!(!user.profiles.contains_key("kimi"));
        assert_eq!(user.limits.max_children, DEFAULT_MAX_CHILDREN);
        assert_eq!(user.limits.max_subagents, DEFAULT_MAX_SUBAGENTS);
        assert!(user.mains["grok"].args.is_empty());
        assert!(user.mains["kimi"].args.is_empty());
        assert_eq!(user.mains["claude"].args, vec!["--model", "sonnet"]);

        let _ = fs::remove_dir_all(&skill);
        let _ = fs::remove_dir_all(&cfg_dir);
    }
}
