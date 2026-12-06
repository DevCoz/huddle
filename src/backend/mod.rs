pub mod hc;

use crate::ipc::Terminal;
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

#[derive(Clone, Debug, Default)]
pub struct TermRecord {
    pub backend: String,
    pub session: String,
    pub address: String,
    pub raw_address: String,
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
        if self.backend.is_empty() {
            KIND_HC
        } else {
            &self.backend
        }
    }

    pub fn local_address(&self) -> &str {
        if !self.raw_address.is_empty() {
            &self.raw_address
        } else {
            &self.address
        }
    }

    pub fn scope(&self) -> String {
        if self.backend_kind() == KIND_HERDR {
            herdr_scope(&self.session)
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

#[derive(Clone, Debug)]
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

#[derive(Clone, Debug)]
pub enum BackendError {
    NotFound(String),
    Blocked(String),
    StatusMismatch(String),
    Finished(String),
    Other(String),
}

impl BackendError {
    pub fn is_not_found(&self) -> bool {
        matches!(self, BackendError::NotFound(_))
    }
}

impl fmt::Display for BackendError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            BackendError::NotFound(m)
            | BackendError::Blocked(m)
            | BackendError::StatusMismatch(m)
            | BackendError::Finished(m)
            | BackendError::Other(m) => f.write_str(m),
        }
    }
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
    #[allow(dead_code)]
    fn read(&self, addr: &str, lines: usize) -> Result<String, BackendError>;
    #[allow(dead_code)]
    fn send(&self, addr: &str, text: &str, if_status: &str) -> Result<(), BackendError>;
    fn watch_events(
        &self,
        stop: Arc<AtomicBool>,
        on_event: &(dyn Fn(Event) + Send + Sync),
    ) -> Result<(), BackendError>;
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

        assert_eq!(
            parse_herdr_session_from_socket("/Users/x/.config/herdr/herdr.sock"),
            "default"
        );
        assert_eq!(
            parse_herdr_session_from_socket("/Users/x/.config/herdr/sessions/dev/herdr.sock"),
            "dev"
        );
    }
}
