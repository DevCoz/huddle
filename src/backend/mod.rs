pub mod hc;
pub mod herdr;
pub mod multi;

use crate::ipc::Terminal;
use miniserde::json::{Number, Object, Value};
use std::collections::BTreeMap;
use std::fmt;
use std::sync::atomic::AtomicBool;
use std::sync::Arc;

pub const KIND_HC: &str = "hc";
pub const KIND_HERDR: &str = "herdr";

/// Session name of every herdr-app terminal.
pub const SCOPE_HERDR_APP: &str = "herdr-app";

pub fn herdr_scope(session: &str) -> String {
    let s = if session.is_empty() { "default" } else { session };
    format!("herdr:{s}")
}

pub fn format_herdr_addr(session: &str, pane_id: &str) -> String {
    let s = if session.is_empty() { "default" } else { session };
    format!("herdr:{s}:{pane_id}")
}

/// Parses a qualified herdr address (`"herdr:<session>:<pane_id>"`).
/// Only the first two colons are delimiters because herdr pane IDs contain colons (`"w1:t1:p1"`).
pub fn parse_herdr_addr(addr: &str) -> Option<(&str, &str)> {
    let rest = addr.strip_prefix("herdr:")?;
    let (sess, pane) = rest.split_once(':')?;
    if sess.is_empty() || pane.is_empty() {
        return None;
    }
    Some((sess, pane))
}

pub fn parse_herdr_session_from_socket(sock: &str) -> String {
    let norm = sock.trim().replace('\\', "/");
    if norm.is_empty() {
        return String::new();
    }
    if norm.ends_with("/.config/herdr/herdr.sock") || norm.ends_with("/herdr/herdr.sock") {
        let parts: Vec<&str> = norm.split('/').collect();
        if !(parts.len() >= 3 && parts[parts.len() - 3] == "sessions") {
            return "default".to_string();
        }
    }
    let parts: Vec<&str> = norm.split('/').collect();
    if parts.len() >= 3 && parts[parts.len() - 3] == "sessions" {
        return parts[parts.len() - 2].to_string();
    }
    String::new()
}

/// Parses a session name ("herdr-app", "herdr:<name>", or bare herdr session name).
#[allow(dead_code)]
pub fn parse_scope(s: &str) -> Option<(&'static str, String)> {
    let s = s.trim();
    if s.is_empty() {
        return None;
    }
    if s == SCOPE_HERDR_APP {
        return Some((KIND_HC, String::new()));
    }
    if let Some(rest) = s.strip_prefix("herdr:") {
        if rest.is_empty() || rest.contains(':') {
            return None;
        }
        return Some((KIND_HERDR, rest.to_string()));
    }
    if s.contains(':') {
        return None;
    }
    Some((KIND_HERDR, s.to_string()))
}

#[derive(Clone)]
pub struct HerdrSessionInfo {
    pub name: String,
    pub running: bool,
    pub default: bool,
}

#[derive(Clone, Default)]
#[cfg_attr(test, derive(Debug))]
pub struct TermRecord {
    pub backend: String,
    pub session: String,
    pub address: String,
    pub raw_address: String,
    #[allow(dead_code)]
    pub workspace_id: String,
    #[allow(dead_code)]
    pub herdr_agent: String,
    pub name: String,
    pub parent: String,
    pub state: String,
    pub cwd: String,
    pub argv: Vec<String>,
    pub foreground_cwd: String,
    pub foreground_name: String,
    pub foreground_argv: Vec<String>,
    pub reported: bool,
    pub has_status: bool,
    pub status_app: String,
    pub status_state: String,
    pub status_msg: String,
    pub title: String,
    pub turn: i64,
    pub labels: BTreeMap<String, String>,
    pub agent_hint: String,
}

impl TermRecord {
    pub fn backend_kind(&self) -> &str {
        if self.backend == KIND_HERDR {
            KIND_HERDR
        } else {
            KIND_HC
        }
    }

    pub fn local_address(&self) -> &str {
        if !self.raw_address.is_empty() {
            &self.raw_address
        } else if let Some((_, pane)) = parse_herdr_addr(&self.address) {
            pane
        } else {
            &self.address
        }
    }

    pub fn scope(&self) -> String {
        if self.backend_kind() == KIND_HERDR {
            let sess = if !self.session.is_empty() {
                self.session.as_str()
            } else {
                parse_herdr_addr(&self.address)
                    .map(|(s, _)| s)
                    .unwrap_or("")
            };
            herdr_scope(sess)
        } else {
            SCOPE_HERDR_APP.to_string()
        }
    }

    pub fn folder(&self) -> &str {
        if !self.foreground_cwd.is_empty() {
            &self.foreground_cwd
        } else {
            &self.cwd
        }
    }

    pub fn program(&self) -> &str {
        if !self.status_app.is_empty() {
            return &self.status_app;
        }
        if !self.agent_hint.is_empty() {
            return &self.agent_hint;
        }
        if !self.foreground_name.is_empty() {
            return &self.foreground_name;
        }
        if let Some(first) = self.foreground_argv.first() {
            if !first.is_empty() {
                return first;
            }
        }
        if let Some(first) = self.argv.first() {
            if !first.is_empty() {
                return first;
            }
        }
        ""
    }

    pub fn to_terminal(&self) -> Terminal {
        Terminal {
            address: self.address.clone(),
            backend: self.backend_kind().to_string(),
            session: self.session.clone(),
            name: self.name.clone(),
            program: self.program().to_string(),
            folder: self.folder().to_string(),
            status: self.status_state.clone(),
            doing: self.status_msg.clone(),
            title: self.title.clone(),
            parent: self.parent.clone(),
            turn: self.turn,
        }
    }
}

#[derive(Clone)]
#[cfg_attr(test, derive(Debug))]
pub enum Event {
    Snapshot {
        backend: String,
        records: Vec<TermRecord>,
    },
    Created {
        terminal: String,
        record: TermRecord,
    },
    Foreground {
        terminal: String,
        cwd: String,
        name: String,
        argv: Vec<String>,
    },
    Status {
        terminal: String,
        reported: bool,
        has_status: bool,
        app: String,
        state: String,
        msg: String,
        turn: i64,
        has_turn: bool,
    },
    Labels {
        terminal: String,
        labels: BTreeMap<String, String>,
    },
    Title {
        terminal: String,
        title: String,
    },
    Finished {
        terminal: String,
    },
    Removed {
        terminal: String,
    },
}

#[derive(Clone)]
#[cfg_attr(test, derive(Debug))]
pub enum BackendError {
    NotFound(String),
    Blocked(String),
    StatusMismatch(String),
    Finished(String),
    ServerNotRunning(String),
    Other(String),
}

impl BackendError {
    pub fn is_not_found(&self) -> bool {
        matches!(self, BackendError::NotFound(_))
    }

    pub fn is_finished(&self) -> bool {
        matches!(self, BackendError::Finished(_))
    }

    pub fn is_blocked(&self) -> bool {
        matches!(self, BackendError::Blocked(_))
    }

    pub fn is_status_mismatch(&self) -> bool {
        matches!(self, BackendError::StatusMismatch(_))
    }

    pub fn is_server_not_running(&self) -> bool {
        matches!(self, BackendError::ServerNotRunning(_))
    }
}

impl fmt::Display for BackendError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            BackendError::NotFound(m)
            | BackendError::Blocked(m)
            | BackendError::StatusMismatch(m)
            | BackendError::Finished(m)
            | BackendError::ServerNotRunning(m)
            | BackendError::Other(m) => f.write_str(m),
        }
    }
}

#[derive(Clone, Default)]
pub struct RunOptions {
    pub backend: String,
    pub session: String,
    pub kind: String,
    pub name: String,
    pub parent: String,
    pub workspace_id: String,
    pub tab_label: String,
    pub cwd: String,
    pub labels: BTreeMap<String, String>,
    pub env: BTreeMap<String, String>,
    pub argv: Vec<String>,
    pub cli_args: Vec<String>,
    pub no_notify: bool,
    pub keep: bool,
    pub trusted: bool,
    pub focus: bool,
}

pub trait Backend: Send + Sync {
    fn list(&self) -> Result<Vec<Terminal>, BackendError> {
        Ok(self
            .list_detailed()?
            .into_iter()
            .map(|r| r.to_terminal())
            .collect())
    }
    fn list_detailed(&self) -> Result<Vec<TermRecord>, BackendError>;
    fn get(&self, addr: &str) -> Result<TermRecord, BackendError>;
    fn set_labels(
        &self,
        addr: &str,
        labels: &BTreeMap<String, String>,
    ) -> Result<(), BackendError>;
    fn read(&self, addr: &str, lines: usize) -> Result<String, BackendError>;
    fn read_ansi(&self, addr: &str) -> Result<String, BackendError>;
    fn send(&self, addr: &str, text: &str, if_status: &str) -> Result<(), BackendError>;
    fn send_force(&self, addr: &str, text: &str) -> Result<(), BackendError>;
    fn keys(&self, addr: &str, keys: &[&str]) -> Result<(), BackendError>;
    fn interrupt(&self, addr: &str) -> Result<(), BackendError>;
    fn kill(&self, addr: &str) -> Result<(), BackendError>;
    fn remove(&self, addr: &str) -> Result<(), BackendError>;
    fn run(&self, opts: &RunOptions) -> Result<TermRecord, BackendError>;
    fn watch_events(
        &self,
        stop: Arc<AtomicBool>,
        on_event: Arc<dyn Fn(Event) + Send + Sync>,
    ) -> Result<(), BackendError>;

    fn ensure_herdr_session(&self, _session: &str) -> bool {
        false
    }
    fn herdr_session_list(&self) -> Vec<HerdrSessionInfo> {
        Vec::new()
    }
    fn has_hc(&self) -> bool {
        true
    }
    fn has_herdr(&self) -> bool {
        false
    }
    fn default_backend(&self) -> &'static str {
        KIND_HC
    }
    fn herdr_sessions(&self) -> Vec<String> {
        Vec::new()
    }
}

// --- Shared JSON extraction helpers for backend modules ---

pub(crate) fn obj_str(o: &Object, key: &str) -> Option<String> {
    match o.get(key) {
        Some(Value::String(s)) => Some(s.clone()),
        _ => None,
    }
}

pub(crate) fn obj_bool(o: &Object, key: &str) -> Option<bool> {
    match o.get(key) {
        Some(Value::Bool(b)) => Some(*b),
        _ => None,
    }
}

pub(crate) fn obj_i64(o: &Object, key: &str) -> Option<i64> {
    match o.get(key) {
        Some(Value::Number(Number::I64(n))) => Some(*n),
        Some(Value::Number(Number::U64(n))) => Some(*n as i64),
        Some(Value::Number(Number::F64(n))) => Some(*n as i64),
        _ => None,
    }
}

pub(crate) fn obj_str_vec(o: &Object, key: &str) -> Vec<String> {
    match o.get(key) {
        Some(Value::Array(arr)) => arr
            .iter()
            .filter_map(|v| match v {
                Value::String(s) => Some(s.clone()),
                _ => None,
            })
            .collect(),
        _ => Vec::new(),
    }
}

pub(crate) fn obj_str_map(o: &Object) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    for (k, v) in o.iter() {
        if let Value::String(s) = v {
            out.insert(k.clone(), s.clone());
        }
    }
    out
}

/// Sleeps for `total_ms` in 100ms increments, returning `false` early if `stop` is set.
pub(crate) fn sleep_interruptible(stop: &AtomicBool, total_ms: u64) -> bool {
    let steps = (total_ms / 100).max(1);
    for _ in 0..steps {
        if stop.load(std::sync::atomic::Ordering::Relaxed) {
            return false;
        }
        std::thread::sleep(std::time::Duration::from_millis(100));
    }
    !stop.load(std::sync::atomic::Ordering::Relaxed)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn scope_parsing_and_socket_session() {
        assert_eq!(parse_scope("herdr-app"), Some((KIND_HC, String::new())));
        assert_eq!(
            parse_scope("herdr:work"),
            Some((KIND_HERDR, "work".to_string()))
        );
        assert_eq!(
            parse_scope("work"),
            Some((KIND_HERDR, "work".to_string()))
        );
        assert_eq!(parse_scope(""), None);
        assert_eq!(parse_scope("herdr:"), None);
        assert_eq!(parse_scope("herdr:a:b"), None);

        let q = format_herdr_addr("huddle2-e2e", "w1:t2:p3");
        assert_eq!(q, "herdr:huddle2-e2e:w1:t2:p3");
        assert_eq!(parse_herdr_addr(&q), Some(("huddle2-e2e", "w1:t2:p3")));
        assert_eq!(parse_herdr_addr("t10"), None);

        assert_eq!(
            parse_herdr_session_from_socket("/Users/x/.config/herdr/herdr.sock"),
            "default"
        );
        assert_eq!(
            parse_herdr_session_from_socket("/tmp/xdg/herdr/herdr.sock"),
            "default"
        );
        assert_eq!(
            parse_herdr_session_from_socket("/Users/x/.config/herdr/sessions/dev/herdr.sock"),
            "dev"
        );
        assert_eq!(parse_herdr_session_from_socket("/tmp/other.sock"), "");
    }
}
