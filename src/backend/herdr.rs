use crate::backend::{
    format_herdr_addr, obj_i64, obj_str, obj_str_map, parse_herdr_addr, sleep_interruptible,
    Backend, BackendError, Event, TermRecord, KIND_HERDR,
};
use crate::config;
use crate::paths;
use miniserde::json::{self, Object, Value};
use std::collections::BTreeMap;
use std::path::PathBuf;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;

const HERDR_POLL_MS: u64 = 3000;

const HERDR_TOKEN_FIELDS: &[&str] = &[
    "id",
    "agent",
    "tier",
    "parent",
    "parent_pane",
    "kind",
    "profile",
    "project",
    "charter",
    "doing",
    "description",
    "managed",
];

pub struct HerdrBackend {
    pub bin: PathBuf,
    pub session: String,
}

impl HerdrBackend {
    pub fn new(bin: PathBuf, session: &str) -> Self {
        let s = session.trim();
        Self {
            bin,
            session: if s.is_empty() {
                "default".to_string()
            } else {
                s.to_string()
            },
        }
    }

    fn session_name(&self) -> &str {
        if self.session.is_empty() {
            "default"
        } else {
            &self.session
        }
    }

    fn local_pane<'a>(&self, addr: &'a str) -> &'a str {
        parse_herdr_addr(addr).map(|(_, p)| p).unwrap_or(addr)
    }

    fn qualify(&self, pane_id: &str) -> String {
        format_herdr_addr(self.session_name(), pane_id)
    }

    fn call(&self, args: &[&str]) -> Result<Value, BackendError> {
        let out = Command::new(&self.bin)
            .arg("--session")
            .arg(self.session_name())
            .args(args)
            .stdin(Stdio::null())
            .output()
            .map_err(|e| BackendError::Other(format!("herdr {}: {e}", short_args(args))))?;

        for stream in [&out.stdout, &out.stderr] {
            let trimmed = String::from_utf8_lossy(stream);
            let trimmed = trimmed.trim();
            if !trimmed.starts_with('{') {
                continue;
            }
            let first_line = trimmed.split('\n').next().unwrap_or(trimmed);
            if let Ok(Value::Object(env)) = json::from_str::<Value>(first_line) {
                if let Some(Value::Object(err_obj)) = env.get("error") {
                    let code = obj_str(err_obj, "code").unwrap_or_default();
                    let msg = obj_str(err_obj, "message").unwrap_or_default();
                    return Err(map_herdr_error(args, &code, &msg));
                }
                if let Some(res) = env.get("result") {
                    return Ok(res.clone());
                }
            }
        }

        if !out.status.success() {
            let stderr = String::from_utf8_lossy(&out.stderr).trim().to_string();
            let msg = if !stderr.is_empty() {
                stderr
            } else {
                let stdout = String::from_utf8_lossy(&out.stdout).trim().to_string();
                if !stdout.is_empty() {
                    stdout
                } else {
                    format!("exited with status {}", out.status.code().unwrap_or(-1))
                }
            };
            if msg.to_ascii_lowercase().contains("not running") {
                return Err(BackendError::ServerNotRunning(msg));
            }
            return Err(BackendError::Other(format!(
                "herdr {} failed: {msg}",
                short_args(args)
            )));
        }
        Ok(Value::Object(Object::new()))
    }

    fn text(&self, args: &[&str]) -> Result<String, BackendError> {
        let out = Command::new(&self.bin)
            .arg("--session")
            .arg(self.session_name())
            .args(args)
            .stdin(Stdio::null())
            .output()
            .map_err(|e| BackendError::Other(format!("herdr {}: {e}", short_args(args))))?;

        if !out.status.success() {
            let stderr = String::from_utf8_lossy(&out.stderr);
            let trimmed = stderr.trim();
            if trimmed.starts_with('{') {
                if let Ok(Value::Object(env)) = json::from_str::<Value>(trimmed) {
                    if let Some(Value::Object(err_obj)) = env.get("error") {
                        let code = obj_str(err_obj, "code").unwrap_or_default();
                        let msg = obj_str(err_obj, "message").unwrap_or_default();
                        return Err(map_herdr_error(args, &code, &msg));
                    }
                }
            }
            let msg = if trimmed.is_empty() {
                format!("exited with status {}", out.status.code().unwrap_or(-1))
            } else {
                trimmed.to_string()
            };
            if msg.to_ascii_lowercase().contains("not running") {
                return Err(BackendError::ServerNotRunning(msg));
            }
            return Err(BackendError::Other(format!(
                "herdr {} failed: {msg}",
                short_args(args)
            )));
        }
        Ok(String::from_utf8_lossy(&out.stdout).replace("\r\n", "\n"))
    }

    fn list_agents(&self) -> Result<Vec<HerdrAgent>, BackendError> {
        let raw = self.call(&["agent", "list"])?;
        let Value::Object(obj) = raw else {
            return Ok(Vec::new());
        };
        let Some(Value::Array(arr)) = obj.get("agents") else {
            return Ok(Vec::new());
        };
        let mut out = Vec::with_capacity(arr.len());
        for v in arr.iter() {
            if let Value::Object(o) = v {
                out.push(parse_herdr_agent(o));
            }
        }
        Ok(out)
    }

    fn list_panes(&self) -> Result<Vec<HerdrPane>, BackendError> {
        let raw = self.call(&["pane", "list"])?;
        let Value::Object(obj) = raw else {
            return Ok(Vec::new());
        };
        let Some(Value::Array(arr)) = obj.get("panes") else {
            return Ok(Vec::new());
        };
        let mut out = Vec::with_capacity(arr.len());
        for v in arr.iter() {
            if let Value::Object(o) = v {
                out.push(parse_herdr_pane(o));
            }
        }
        Ok(out)
    }

    fn get_pane(&self, pane_id: &str) -> Result<HerdrPane, BackendError> {
        let raw = self.call(&["pane", "get", pane_id])?;
        let Value::Object(obj) = raw else {
            return Err(BackendError::NotFound(format!("pane {pane_id} not found")));
        };
        match obj.get("pane") {
            Some(Value::Object(o)) => Ok(parse_herdr_pane(o)),
            _ => Err(BackendError::NotFound(format!("pane {pane_id} not found"))),
        }
    }

    fn get_agent(&self, target: &str) -> Result<HerdrAgent, BackendError> {
        if target.is_empty() {
            return Err(BackendError::NotFound("empty agent target".into()));
        }
        let raw = self.call(&["agent", "get", target])?;
        let Value::Object(obj) = raw else {
            return Err(BackendError::NotFound(format!("agent {target} not found")));
        };
        match obj.get("agent") {
            Some(Value::Object(o)) => Ok(parse_herdr_agent(o)),
            _ => Err(BackendError::NotFound(format!("agent {target} not found"))),
        }
    }

    fn resolve_agent_target(&self, addr: &str) -> String {
        let pane_id = self.local_pane(addr);
        if let Ok(pane) = self.get_pane(pane_id) {
            if let Some(target) = pane.tokens.get("huddle_agent") {
                if !target.is_empty() {
                    return target.clone();
                }
            }
        }
        pane_id.to_string()
    }

    fn map_pane_record(&self, p: &HerdrPane, ag: Option<&HerdrAgent>) -> TermRecord {
        let mut labels = BTreeMap::new();
        for &field in HERDR_TOKEN_FIELDS {
            if let Some(v) = p.tokens.get(&format!("huddle_{field}")) {
                if !v.is_empty() {
                    labels.insert(format!("huddle.{field}"), v.clone());
                }
            }
        }
        let mut herdr_target = p
            .tokens
            .get("huddle_agent")
            .filter(|s| !s.is_empty())
            .cloned()
            .unwrap_or_default();
        if herdr_target.is_empty() {
            if let Some(a) = ag {
                if !a.name.is_empty() {
                    herdr_target = a.name.clone();
                }
            }
        }
        if herdr_target.is_empty() {
            herdr_target = p.pane_id.clone();
        }

        let mut rec = TermRecord {
            backend: KIND_HERDR.to_string(),
            session: self.session_name().to_string(),
            address: self.qualify(&p.pane_id),
            raw_address: p.pane_id.clone(),
            workspace_id: p.workspace_id.clone(),
            herdr_agent: herdr_target.clone(),
            name: herdr_target,
            state: "live".to_string(),
            cwd: p.cwd.clone(),
            foreground_cwd: p.foreground_cwd.clone(),
            title: p.title.clone(),
            labels,
            ..Default::default()
        };
        if let Some(a) = ag {
            rec.reported = true;
            rec.has_status = !a.agent_status.is_empty();
            rec.status_app = a.agent.clone();
            rec.status_state = a.agent_status.clone();
            rec.turn = a.state_change_seq;
            if !a.name.is_empty() {
                rec.name = a.name.clone();
            }
        }
        rec
    }
}

struct HerdrAgent {
    pane_id: String,
    name: String,
    agent: String,
    agent_status: String,
    state_change_seq: i64,
}

struct HerdrPane {
    pane_id: String,
    workspace_id: String,
    cwd: String,
    foreground_cwd: String,
    title: String,
    tokens: BTreeMap<String, String>,
}

fn parse_herdr_agent(o: &Object) -> HerdrAgent {
    HerdrAgent {
        pane_id: obj_str(o, "pane_id").unwrap_or_default(),
        name: obj_str(o, "name").unwrap_or_default(),
        agent: obj_str(o, "agent").unwrap_or_default(),
        agent_status: obj_str(o, "agent_status").unwrap_or_default(),
        state_change_seq: obj_i64(o, "state_change_seq").unwrap_or(0),
    }
}

fn parse_herdr_pane(o: &Object) -> HerdrPane {
    let tokens = match o.get("tokens") {
        Some(Value::Object(to)) => obj_str_map(to),
        _ => BTreeMap::new(),
    };
    HerdrPane {
        pane_id: obj_str(o, "pane_id").unwrap_or_default(),
        workspace_id: obj_str(o, "workspace_id").unwrap_or_default(),
        cwd: obj_str(o, "cwd").unwrap_or_default(),
        foreground_cwd: obj_str(o, "foreground_cwd").unwrap_or_default(),
        title: obj_str(o, "title").unwrap_or_default(),
        tokens,
    }
}

fn short_args(args: &[&str]) -> String {
    match args {
        [] => String::new(),
        [a] => (*a).to_string(),
        [a, b, ..] => format!("{a} {b}"),
    }
}

fn map_herdr_error(args: &[&str], code: &str, msg: &str) -> BackendError {
    let full = format!("herdr {}: {msg}", short_args(args));
    match code {
        "agent_not_found" | "pane_not_found" | "not_found" => BackendError::NotFound(full),
        "server_not_running" => BackendError::ServerNotRunning(full),
        _ if msg.to_ascii_lowercase().contains("not running") => {
            BackendError::ServerNotRunning(full)
        }
        _ => BackendError::Other(full),
    }
}

pub fn find_herdr() -> Result<PathBuf, String> {
    if cfg!(windows) {
        return Err("herdr backend is not supported on Windows".into());
    }
    if let Some(p) = config::look_path("herdr") {
        return Ok(p);
    }
    let mut candidates = Vec::new();
    if let Ok(home) = paths::home_dir() {
        candidates.push(home.join(".local").join("bin").join("herdr"));
    }
    if cfg!(target_os = "macos") {
        candidates.push(PathBuf::from("/opt/homebrew/bin/herdr"));
    }
    for c in candidates {
        if c.is_file() {
            return Ok(c);
        }
    }
    Err("herdr executable not found on PATH or ~/.local/bin/herdr".into())
}

impl Backend for HerdrBackend {
    fn list_detailed(&self) -> Result<Vec<TermRecord>, BackendError> {
        let panes = match self.list_panes() {
            Ok(p) => p,
            Err(e) if e.is_server_not_running() => return Ok(Vec::new()),
            Err(e) => return Err(e),
        };
        let agents = match self.list_agents() {
            Ok(a) => a,
            Err(e) if e.is_server_not_running() => return Ok(Vec::new()),
            Err(e) => return Err(e),
        };

        let mut by_pane: BTreeMap<&str, &HerdrAgent> = BTreeMap::new();
        for a in &agents {
            if !a.pane_id.is_empty() {
                by_pane.insert(a.pane_id.as_str(), a);
            }
        }
        let mut out = Vec::with_capacity(panes.len());
        for p in &panes {
            let ag = by_pane.get(p.pane_id.as_str()).copied();
            out.push(self.map_pane_record(p, ag));
        }
        Ok(out)
    }

    fn get(&self, addr: &str) -> Result<TermRecord, BackendError> {
        let pane_id = self.local_pane(addr);
        let pane = self.get_pane(pane_id)?;
        let mut ag = None;
        if let Some(target) = pane.tokens.get("huddle_agent") {
            if !target.is_empty() {
                if let Ok(a) = self.get_agent(target) {
                    ag = Some(a);
                }
            }
        }
        if ag.is_none() {
            if let Ok(a) = self.get_agent(pane_id) {
                ag = Some(a);
            }
        }
        Ok(self.map_pane_record(&pane, ag.as_ref()))
    }

    fn set_labels(
        &self,
        addr: &str,
        labels: &BTreeMap<String, String>,
    ) -> Result<(), BackendError> {
        if labels.is_empty() {
            return Ok(());
        }
        let pane_id = self.local_pane(addr);
        let pane = self.get_pane(pane_id)?;

        let mut merged: BTreeMap<String, String> = BTreeMap::new();
        for &field in HERDR_TOKEN_FIELDS {
            if let Some(v) = pane.tokens.get(&format!("huddle_{field}")) {
                if !v.is_empty() {
                    merged.insert(field.to_string(), v.clone());
                }
            }
        }
        for (k, v) in labels {
            if let Some(field) = k.strip_prefix("huddle.") {
                if v.is_empty() {
                    merged.remove(field);
                } else {
                    merged.insert(field.to_string(), v.clone());
                }
            }
        }
        if !merged.contains_key("agent") {
            merged.insert("agent".to_string(), pane_id.to_string());
        }

        let id = merged.get("id").map(String::as_str).unwrap_or("");
        let tier = merged.get("tier").map(String::as_str).unwrap_or("");
        let parent = merged.get("parent").map(String::as_str).unwrap_or("");
        let charter = merged.get("charter").map(String::as_str).unwrap_or("");
        let desc = merged.get("description").map(String::as_str).unwrap_or("");
        let doing = merged.get("doing").map(String::as_str).unwrap_or("");

        let display_owned;
        let display = if tier == "sub" {
            let short = id.split_once('/').map(|(_, a)| a).unwrap_or(id);
            display_owned = format!("{short} ← {parent}");
            display_owned.as_str()
        } else if !id.is_empty() {
            id
        } else {
            pane_id
        };
        let title = if tier == "sub" { desc } else { charter };

        let mut owned: Vec<String> = Vec::with_capacity(48);
        owned.push("pane".into());
        owned.push("report-metadata".into());
        owned.push(pane_id.into());
        owned.push("--source".into());
        owned.push("huddle".into());
        owned.push("--display-agent".into());
        owned.push(display.into());
        if !title.is_empty() {
            owned.push("--title".into());
            owned.push(title.into());
        } else {
            owned.push("--clear-title".into());
        }
        owned.push("--token".into());
        owned.push("huddle=1".into());
        for &field in HERDR_TOKEN_FIELDS {
            let tok = format!("huddle_{field}");
            if let Some(v) = merged.get(field) {
                if !v.is_empty() {
                    owned.push("--token".into());
                    owned.push(format!("{tok}={v}"));
                    continue;
                }
            }
            owned.push("--clear-token".into());
            owned.push(tok);
        }
        if !doing.is_empty() {
            owned.push("--state-label".into());
            owned.push(format!("working={doing}"));
        } else {
            owned.push("--clear-state-labels".into());
        }

        let refs: Vec<&str> = owned.iter().map(String::as_str).collect();
        self.call(&refs)?;
        Ok(())
    }

    fn read(&self, addr: &str, lines: usize) -> Result<String, BackendError> {
        let pane_id = self.local_pane(addr);
        if lines < 40 {
            self.text(&["pane", "read", pane_id, "--source", "visible"])
        } else {
            let n = lines.to_string();
            self.text(&[
                "pane",
                "read",
                pane_id,
                "--source",
                "recent-unwrapped",
                "--lines",
                &n,
            ])
        }
    }

    fn read_ansi(&self, addr: &str) -> Result<String, BackendError> {
        let pane_id = self.local_pane(addr);
        self.text(&[
            "pane",
            "read",
            pane_id,
            "--source",
            "visible",
            "--format",
            "ansi",
        ])
    }

    fn send(&self, addr: &str, text: &str, _if_status: &str) -> Result<(), BackendError> {
        let target = self.resolve_agent_target(addr);
        let pane_id = self.local_pane(addr);
        match self.call(&["agent", "prompt", &target, text]) {
            Ok(_) => Ok(()),
            Err(e) if e.is_not_found() && target != pane_id => {
                self.call(&["agent", "prompt", pane_id, text])?;
                Ok(())
            }
            Err(e) => Err(e),
        }
    }

    fn keys(&self, addr: &str, keys: &[&str]) -> Result<(), BackendError> {
        if keys.is_empty() {
            return Ok(());
        }
        let pane_id = self.local_pane(addr);
        let mut args = Vec::with_capacity(3 + keys.len());
        args.push("pane");
        args.push("send-keys");
        args.push(pane_id);
        args.extend_from_slice(keys);
        self.call(&args)?;
        Ok(())
    }

    fn kill(&self, addr: &str) -> Result<(), BackendError> {
        let pane_id = self.local_pane(addr);
        match self.call(&["pane", "close", pane_id]) {
            Ok(_) => Ok(()),
            Err(e) if e.is_not_found() => Ok(()),
            Err(e) => Err(e),
        }
    }

    fn remove(&self, _addr: &str) -> Result<(), BackendError> {
        Ok(())
    }

    fn watch_events(
        &self,
        stop: Arc<AtomicBool>,
        on_event: Arc<dyn Fn(Event) + Send + Sync>,
    ) -> Result<(), BackendError> {
        let mut prev: BTreeMap<String, TermRecord> = BTreeMap::new();

        loop {
            if stop.load(Ordering::Relaxed) {
                return Ok(());
            }
            if let Ok(recs) = self.list_detailed() {
                let mut cur: BTreeMap<String, TermRecord> = BTreeMap::new();
                for r in recs {
                    cur.insert(r.address.clone(), r);
                }

                for (addr, r) in &cur {
                    match prev.get(addr) {
                        None => {
                            on_event(Event::Created {
                                terminal: addr.clone(),
                                record: r.clone(),
                            });
                            if r.reported && r.has_status {
                                on_event(Event::Status {
                                    terminal: addr.clone(),
                                    reported: r.reported,
                                    has_status: r.has_status,
                                    app: r.status_app.clone(),
                                    state: r.status_state.clone(),
                                    msg: String::new(),
                                    turn: r.turn,
                                    has_turn: true,
                                });
                            }
                        }
                        Some(old) => {
                            if old.labels != r.labels {
                                on_event(Event::Labels {
                                    terminal: addr.clone(),
                                    labels: r.labels.clone(),
                                });
                            }
                            if old.reported != r.reported
                                || old.has_status != r.has_status
                                || old.status_app != r.status_app
                                || old.status_state != r.status_state
                                || old.turn != r.turn
                            {
                                on_event(Event::Status {
                                    terminal: addr.clone(),
                                    reported: r.reported,
                                    has_status: r.has_status,
                                    app: r.status_app.clone(),
                                    state: r.status_state.clone(),
                                    msg: String::new(),
                                    turn: r.turn,
                                    has_turn: true,
                                });
                            }
                        }
                    }
                }

                for addr in prev.keys() {
                    if !cur.contains_key(addr) {
                        on_event(Event::Removed {
                            terminal: addr.clone(),
                        });
                    }
                }
                prev = cur;
            }

            if !sleep_interruptible(&stop, HERDR_POLL_MS) {
                return Ok(());
            }
        }
    }
}
