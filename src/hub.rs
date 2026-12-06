use crate::backend::{
    format_herdr_addr, herdr_scope, parse_herdr_session_from_socket, Backend, Event, TermRecord,
    KIND_HERDR, SCOPE_HERDR_APP,
};
use crate::config;
use crate::ipc::{AgentRecord, FromInfo, MeArgs, PeersResult, ProfilesResult, Terminal};
use crate::paths;
use crate::util::{atomic_write_private, now_unix_f64};
use miniserde::json;
use miniserde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::thread;
use std::time::Duration;

pub const LABEL_ID: &str = "huddle.id";
pub const LABEL_TIER: &str = "huddle.tier";
pub const LABEL_KIND: &str = "huddle.kind";
pub const LABEL_PROJECT: &str = "huddle.project";
pub const LABEL_CHARTER: &str = "huddle.charter";
pub const LABEL_DOING: &str = "huddle.doing";
pub const LABEL_PARENT: &str = "huddle.parent";
pub const LABEL_PROFILE: &str = "huddle.profile";
pub const LABEL_DESCRIPTION: &str = "huddle.description";
pub const LABEL_MANAGED: &str = "huddle.managed";

#[derive(Debug)]
pub enum HubError {
    Refused(String),
    Internal(String),
}

impl HubError {
    pub fn refused(msg: impl Into<String>) -> Self {
        HubError::Refused(msg.into())
    }
}

// --- Detection & Naming (port of internal/hub/kinds.go) ---

pub fn detect_kind(rec: &TermRecord) -> &'static str {
    if !rec.state.is_empty() && rec.state != "live" {
        return "";
    }
    if !rec.reported || !rec.has_status {
        return "";
    }
    let k = map_app_word(&rec.status_app);
    if !k.is_empty() {
        return k;
    }
    if let Some(first) = rec.foreground_argv.first() {
        let k = map_argv0(first);
        if !k.is_empty() {
            return k;
        }
    }
    ""
}

fn map_app_word(app: &str) -> &'static str {
    match app.trim().to_ascii_lowercase().as_str() {
        "claude-code" | "claude" => "claude",
        "codex" | "codex-cli" => "codex",
        "kimi" | "kimi-code" | "kimi-cli" => "kimi",
        "grok" | "grok-cli" => "grok",
        "antigravity" | "agy" => "agy",
        _ => "",
    }
}

fn map_argv0(argv0: &str) -> &'static str {
    let trimmed = argv0.trim_end_matches(['/', '\\']);
    let base = trimmed
        .rsplit_once(['/', '\\'])
        .map(|(_, b)| b)
        .unwrap_or(trimmed)
        .trim()
        .to_ascii_lowercase();
    let base = base.strip_suffix(".exe").unwrap_or(&base);
    match base {
        "claude" => "claude",
        "codex" => "codex",
        "kimi" | "kimi-code" => "kimi",
        "grok" => "grok",
        "agy" => "agy",
        _ => "",
    }
}

/// Hand-written port of 1.x / Go `Slug` without regex.
pub fn slug(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut last_dash = false;
    for c in text.chars() {
        let lc = c.to_ascii_lowercase();
        if lc.is_ascii_lowercase() || lc.is_ascii_digit() {
            out.push(lc);
            last_dash = false;
        } else if !last_dash && !out.is_empty() {
            out.push('-');
            last_dash = true;
        }
    }
    let trimmed = out.trim_matches('-');
    if trimmed
        .as_bytes()
        .first()
        .is_some_and(|b| b.is_ascii_lowercase())
    {
        trimmed.to_string()
    } else {
        format!("w-{trimmed}").trim_end_matches('-').to_string()
    }
}

fn trim_cap(s: &str, max_len: usize) -> String {
    let end = if s.len() > max_len { max_len } else { s.len() };
    s[..end].trim_end_matches('-').to_string()
}

pub fn main_id(project: &str, identity: &str) -> String {
    let trimmed = project.trim_end_matches(['/', '\\']);
    let base = Path::new(trimmed)
        .file_name()
        .and_then(|s| s.to_str())
        .filter(|s| !s.is_empty() && *s != ".")
        .unwrap_or("root");
    let workspace = slug(base);
    let id = slug(identity);
    let prefix = format!("{workspace}-");
    if id.starts_with(&prefix) {
        return trim_cap(&id, 40);
    }
    let room = (40usize.saturating_sub(id.len() + 1)).max(12);
    let ws = trim_cap(&workspace, room);
    trim_cap(&format!("{ws}-{id}"), 40)
}

pub fn unique_main_id(base: &str, taken: &BTreeSet<String>) -> String {
    if !taken.contains(base) {
        return base.to_string();
    }
    for n in 2usize.. {
        let suffix = format!("-{n}");
        let prefix = if base.len() + suffix.len() > 40 {
            trim_cap(base, 40 - suffix.len())
        } else {
            base.to_string()
        };
        let cand = format!("{prefix}{suffix}");
        if !taken.contains(&cand) {
            return cand;
        }
    }
    unreachable!()
}

pub fn project_root(cwd: &str) -> String {
    if cwd.is_empty() {
        return paths::home_dir()
            .map(|p| p.to_string_lossy().into_owned())
            .unwrap_or_default();
    }
    if let Ok(out) = Command::new("git")
        .args(["-C", cwd, "rev-parse", "--show-toplevel"])
        .stdin(Stdio::null())
        .output()
    {
        if out.status.success() {
            let top = String::from_utf8_lossy(&out.stdout).trim().to_string();
            if !top.is_empty() {
                return top;
            }
        }
    }
    cwd.to_string()
}

pub fn short_name(id: &str) -> &str {
    id.split_once('/').map(|(_, after)| after).unwrap_or(id)
}

// --- mains.json remembered charters ---

#[derive(Serialize, Deserialize, Clone, Debug, Default)]
struct MainMemoryEntry {
    charter: String,
    updated: f64,
}

fn read_mains_map(path: &Path) -> BTreeMap<String, MainMemoryEntry> {
    let Ok(raw) = fs::read_to_string(path) else {
        return BTreeMap::new();
    };
    json::from_str::<BTreeMap<String, MainMemoryEntry>>(&raw).unwrap_or_default()
}

// --- Hub ---

pub struct Hub {
    backend: Arc<dyn Backend>,
    mains_path: PathBuf,
    log: Arc<dyn Fn(&str) + Send + Sync>,
    adopt_mu: Mutex<()>,
    terms: RwLock<BTreeMap<String, TermRecord>>,
    mains_mu: Mutex<()>,
}

impl Hub {
    pub fn new(
        backend: Arc<dyn Backend>,
        mains_path: PathBuf,
        log: Arc<dyn Fn(&str) + Send + Sync>,
    ) -> Arc<Self> {
        Arc::new(Self {
            backend,
            mains_path,
            log,
            adopt_mu: Mutex::new(()),
            terms: RwLock::new(BTreeMap::new()),
            mains_mu: Mutex::new(()),
        })
    }

    pub fn start(self: &Arc<Self>, stop: Arc<AtomicBool>) -> thread::JoinHandle<()> {
        if let Err(e) = self.sync_and_adopt() {
            (self.log)(&format!("initial adopt failed: {e}"));
        }
        let hub = Arc::clone(self);
        thread::spawn(move || hub.watch_events_loop(stop))
    }

    fn watch_events_loop(self: Arc<Self>, stop: Arc<AtomicBool>) {
        while !stop.load(Ordering::Relaxed) {
            let h = Arc::clone(&self);
            let res = self.backend.watch_events(Arc::clone(&stop), &move |ev| {
                h.handle_event(ev);
            });
            if stop.load(Ordering::Relaxed) {
                break;
            }
            if let Err(e) = res {
                (self.log)(&format!("hc events disconnected ({e}); reconnecting"));
            }
            for _ in 0..10 {
                if stop.load(Ordering::Relaxed) {
                    return;
                }
                thread::sleep(Duration::from_millis(100));
            }
        }
    }

    fn handle_event(self: &Arc<Self>, ev: Event) {
        let mut adopt_addr: Option<String> = None;
        let is_snapshot = matches!(ev, Event::Snapshot { .. });

        {
            let mut terms = self.terms.write().unwrap();
            match ev {
                Event::Snapshot { backend, records } => {
                    let mut next = BTreeMap::new();
                    if !backend.is_empty() {
                        for (k, v) in terms.iter() {
                            if v.backend_kind() != backend {
                                next.insert(k.clone(), v.clone());
                            }
                        }
                    }
                    for r in records {
                        if r.state.is_empty() || r.state == "live" {
                            next.insert(r.address.clone(), r);
                        }
                    }
                    *terms = next;
                }
                Event::Created { terminal, record } => {
                    let need = needs_adoption(&record);
                    terms.insert(terminal.clone(), record);
                    if need {
                        adopt_addr = Some(terminal);
                    }
                }
                Event::Foreground {
                    terminal,
                    cwd,
                    name,
                    argv,
                } => {
                    if let Some(rec) = terms.get_mut(&terminal) {
                        rec.foreground_cwd = cwd;
                        rec.foreground_name = name;
                        rec.foreground_argv = argv;
                    }
                }
                Event::Status {
                    terminal,
                    reported,
                    has_status,
                    app,
                    state,
                    msg,
                } => {
                    if let Some(rec) = terms.get_mut(&terminal) {
                        rec.reported = reported;
                        rec.has_status = has_status;
                        rec.status_app = app;
                        rec.status_state = state;
                        rec.status_msg = msg;
                        if needs_adoption(rec) {
                            adopt_addr = Some(terminal);
                        }
                    } else if reported && has_status {
                        adopt_addr = Some(terminal);
                    }
                }
                Event::Labels { terminal, labels } => {
                    if let Some(rec) = terms.get_mut(&terminal) {
                        rec.labels = labels;
                        if needs_adoption(rec) {
                            adopt_addr = Some(terminal);
                        }
                    }
                }
                Event::Title { terminal, title } => {
                    if let Some(rec) = terms.get_mut(&terminal) {
                        rec.title = title;
                    }
                }
                Event::Finished { terminal } | Event::Removed { terminal } => {
                    terms.remove(&terminal);
                }
            }
        }

        if is_snapshot {
            let hub = Arc::clone(self);
            thread::spawn(move || {
                if let Err(e) = hub.sync_and_adopt() {
                    (hub.log)(&format!("snapshot adopt error: {e}"));
                }
            });
            return;
        }

        if let Some(addr) = adopt_addr {
            let hub = Arc::clone(self);
            thread::spawn(move || {
                if let Err(e) = hub.adopt_address(&addr) {
                    (hub.log)(&format!("adopt {addr} error: {e}"));
                }
            });
        }
    }

    pub fn sync_and_adopt(&self) -> Result<(), String> {
        let _guard = self.adopt_mu.lock().unwrap();
        let recs = self
            .backend
            .list_detailed()
            .map_err(|e| e.to_string())?;

        let mut term_map: BTreeMap<String, TermRecord> = BTreeMap::new();
        for r in recs {
            term_map.insert(r.address.clone(), r);
        }

        let addrs: Vec<String> = term_map.keys().cloned().collect();
        for addr in addrs {
            let rec = match term_map.get(&addr) {
                Some(r) if needs_adoption(r) => r.clone(),
                _ => continue,
            };
            match self.adopt_one_locked(rec, &term_map) {
                Ok(updated) => {
                    term_map.insert(addr, updated);
                }
                Err(e) if e.is_not_found() => {
                    term_map.remove(&addr);
                }
                Err(e) => return Err(e.to_string()),
            }
        }

        let mut terms = self.terms.write().unwrap();
        *terms = term_map;
        Ok(())
    }

    fn adopt_address(&self, addr: &str) -> Result<(), String> {
        let _guard = self.adopt_mu.lock().unwrap();
        let fresh = match self.backend.get(addr) {
            Ok(r) => r,
            Err(e) if e.is_not_found() => return Ok(()),
            Err(e) => return Err(e.to_string()),
        };
        if !needs_adoption(&fresh) {
            self.terms
                .write()
                .unwrap()
                .insert(addr.to_string(), fresh);
            return Ok(());
        }

        let mut snapshot = self.terms.read().unwrap().clone();
        snapshot.insert(addr.to_string(), fresh.clone());

        let updated = match self.adopt_one_locked(fresh, &snapshot) {
            Ok(u) => u,
            Err(e) if e.is_not_found() => return Ok(()),
            Err(e) => return Err(e.to_string()),
        };
        self.terms
            .write()
            .unwrap()
            .insert(addr.to_string(), updated);
        Ok(())
    }

    fn adopt_one_locked(
        &self,
        mut rec: TermRecord,
        all: &BTreeMap<String, TermRecord>,
    ) -> Result<TermRecord, crate::backend::BackendError> {
        let kind = detect_kind(&rec);
        if kind.is_empty() {
            return Ok(rec);
        }

        let cwd = rec.folder().to_string();
        let project = project_root(&cwd);

        let mut taken = BTreeSet::new();
        for (addr, other) in all {
            if addr == &rec.address {
                continue;
            }
            if !other.state.is_empty() && other.state != "live" {
                continue;
            }
            if let Some(a) = to_agent_record(other) {
                if !a.id.is_empty() {
                    taken.insert(a.id);
                }
            }
        }

        let base = main_id(&project, kind);
        let agent_id = unique_main_id(&base, &taken);
        let charter = self.remembered_charter(&agent_id);

        let mut labels = BTreeMap::new();
        labels.insert(LABEL_ID.to_string(), agent_id.clone());
        labels.insert(LABEL_TIER.to_string(), "main".to_string());
        labels.insert(LABEL_KIND.to_string(), kind.to_string());
        labels.insert(LABEL_PROJECT.to_string(), project.clone());
        labels.insert(LABEL_CHARTER.to_string(), charter.clone());
        labels.insert(LABEL_DOING.to_string(), String::new());

        self.backend.set_labels(&rec.address, &labels)?;

        for (k, v) in labels {
            if v.is_empty() {
                rec.labels.remove(&k);
            } else {
                rec.labels.insert(k, v);
            }
        }
        (self.log)(&format!(
            "adopted terminal={} id={agent_id} kind={kind} project={project}",
            rec.address
        ));
        Ok(rec)
    }

    fn remembered_charter(&self, agent_id: &str) -> String {
        if self.mains_path.as_os_str().is_empty() {
            return String::new();
        }
        let _guard = self.mains_mu.lock().unwrap();
        let data = read_mains_map(&self.mains_path);
        data.get(agent_id)
            .map(|e| e.charter.clone())
            .unwrap_or_default()
    }

    fn remember_charter(&self, agent_id: &str, charter: &str) -> Result<(), String> {
        if self.mains_path.as_os_str().is_empty() {
            return Ok(());
        }
        let _guard = self.mains_mu.lock().unwrap();
        let mut data = read_mains_map(&self.mains_path);
        if data
            .get(agent_id)
            .is_some_and(|cur| cur.charter == charter)
        {
            return Ok(());
        }
        data.insert(
            agent_id.to_string(),
            MainMemoryEntry {
                charter: charter.to_string(),
                updated: now_unix_f64(),
            },
        );
        let encoded = format!("{}\n", json::to_string(&data));
        atomic_write_private(&self.mains_path, encoded.as_bytes())
    }

    // --- Queries & Commands ---

    pub fn list_terminals(&self) -> Result<Vec<Terminal>, HubError> {
        self.backend
            .list()
            .map_err(|e| HubError::Internal(e.to_string()))
    }

    pub fn profiles(&self) -> Result<ProfilesResult, HubError> {
        let cfg = config::load().map_err(HubError::Internal)?;
        let mut out = Vec::with_capacity(cfg.profile_order.len());
        for name in &cfg.profile_order {
            if let Some(p) = cfg.profiles.get(name) {
                if config::find_cli(&p.kind).is_some() {
                    out.push(p.to_dto());
                }
            }
        }
        Ok(ProfilesResult { profiles: out })
    }

    pub fn peers(&self, from: &FromInfo, query: &[String]) -> Result<PeersResult, HubError> {
        self.sync_and_adopt().map_err(HubError::Internal)?;
        let caller = self.resolve_caller(from);
        let you = caller.as_ref().map(|c| c.id.clone()).unwrap_or_default();
        let scope = self.caller_scope(from, caller.as_ref());

        let mains = self.list_mains_in(&scope);
        let words: Vec<String> = query
            .iter()
            .map(|w| w.trim().to_ascii_lowercase())
            .filter(|w| !w.is_empty())
            .collect();

        let filtered: Vec<AgentRecord> = mains
            .into_iter()
            .filter(|m| {
                if words.is_empty() {
                    return true;
                }
                let haystack = format!(
                    "{} {} {} {}",
                    m.id, m.charter, m.doing, m.project
                )
                .to_ascii_lowercase();
                words.iter().all(|w| haystack.contains(w.as_str()))
            })
            .collect();

        Ok(PeersResult {
            you,
            scope,
            agents: filtered,
        })
    }

    pub fn me(&self, from: &FromInfo, args: MeArgs) -> Result<AgentRecord, HubError> {
        self.sync_and_adopt().map_err(HubError::Internal)?;
        let mut caller = self.resolve_caller(from).ok_or_else(|| {
            HubError::refused(
                "you are not a huddle agent (HC_TERMINAL_ID/HERDR_PANE_ID is unset or this terminal has no agent)",
            )
        })?;

        let mut updates = BTreeMap::new();
        let charter_changed = args.charter.is_some();
        if let Some(c) = args.charter {
            let trimmed = c.trim().to_string();
            updates.insert(LABEL_CHARTER.to_string(), trimmed.clone());
            caller.charter = trimmed;
        }
        if let Some(d) = args.doing {
            let trimmed = d.trim().to_string();
            updates.insert(LABEL_DOING.to_string(), trimmed.clone());
            caller.doing = trimmed;
        }

        if !updates.is_empty() {
            self.backend
                .set_labels(&caller.terminal, &updates)
                .map_err(|e| HubError::Internal(e.to_string()))?;
            if charter_changed && caller.tier == "main" {
                if let Err(e) = self.remember_charter(&caller.id, &caller.charter) {
                    (self.log)(&format!(
                        "remember charter failed for {}: {e}",
                        caller.id
                    ));
                }
            }
            let mut terms = self.terms.write().unwrap();
            if let Some(rec) = terms.get_mut(&caller.terminal) {
                for (k, v) in updates {
                    if v.is_empty() {
                        rec.labels.remove(&k);
                    } else {
                        rec.labels.insert(k, v);
                    }
                }
            }
        }
        Ok(caller)
    }

    fn list_mains_in(&self, scope: &str) -> Vec<AgentRecord> {
        let terms = self.terms.read().unwrap();
        let mut rows: Vec<AgentRecord> = terms
            .values()
            .filter_map(to_agent_record)
            .filter(|a| a.tier == "main" && in_scope(a, scope))
            .collect();
        rows.sort_by(|a, b| a.id.cmp(&b.id).then_with(|| a.terminal.cmp(&b.terminal)));
        rows
    }

    fn resolve_caller(&self, from: &FromInfo) -> Option<AgentRecord> {
        let pane_id = from.env_val("HERDR_PANE_ID");
        let term_id = from.env_val("HC_TERMINAL_ID");
        let huddle_id = from.env_val("HUDDLE_ID");

        let terms = self.terms.read().unwrap();
        if !pane_id.is_empty() {
            let q_addr = format_herdr_addr(&herdr_session_from_env(from), pane_id);
            if let Some(rec) = terms.get(&q_addr) {
                if let Some(a) = to_agent_record(rec) {
                    return Some(a);
                }
            }
            for rec in terms.values() {
                if rec.backend_kind() == KIND_HERDR && rec.local_address() == pane_id {
                    if let Some(a) = to_agent_record(rec) {
                        return Some(a);
                    }
                }
            }
        }
        if !term_id.is_empty() {
            if let Some(rec) = terms.get(term_id) {
                if let Some(a) = to_agent_record(rec) {
                    return Some(a);
                }
            }
        }
        if !huddle_id.is_empty() {
            for rec in terms.values() {
                if let Some(a) = to_agent_record(rec) {
                    if a.id == huddle_id {
                        return Some(a);
                    }
                }
            }
        }
        None
    }

    fn caller_scope(&self, from: &FromInfo, caller: Option<&AgentRecord>) -> String {
        if let Some(c) = caller {
            return c.scope.clone();
        }
        if !from.env_val("HERDR_PANE_ID").is_empty()
            || !from.env_val("HERDR_SOCKET_PATH").is_empty()
            || !from.env_val("HUDDLE_HERDR_SESSION").is_empty()
        {
            return herdr_scope(&herdr_session_from_env(from));
        }
        if !from.env_val("HC_TERMINAL_ID").is_empty() {
            return SCOPE_HERDR_APP.to_string();
        }
        String::new()
    }
}

fn herdr_session_from_env(from: &FromInfo) -> String {
    let s = from.env_val("HUDDLE_HERDR_SESSION").trim();
    if !s.is_empty() {
        return s.to_string();
    }
    let s = parse_herdr_session_from_socket(from.env_val("HERDR_SOCKET_PATH"));
    if !s.is_empty() {
        return s;
    }
    "default".to_string()
}

fn in_scope(a: &AgentRecord, scope: &str) -> bool {
    scope.is_empty() || a.scope == scope
}

fn needs_adoption(rec: &TermRecord) -> bool {
    let kind = detect_kind(rec);
    if kind.is_empty() {
        return false;
    }
    let tier = rec.labels.get(LABEL_TIER).map(String::as_str).unwrap_or("");
    if !tier.is_empty() && tier != "main" {
        return false;
    }
    let id = rec.labels.get(LABEL_ID).map(String::as_str).unwrap_or("");
    let lbl_kind = rec.labels.get(LABEL_KIND).map(String::as_str).unwrap_or("");
    if !id.is_empty() && tier == "main" && lbl_kind == kind {
        return false;
    }
    true
}

pub fn to_agent_record(rec: &TermRecord) -> Option<AgentRecord> {
    if !rec.state.is_empty() && rec.state != "live" {
        return None;
    }
    let id = rec.labels.get(LABEL_ID)?.as_str();
    let tier = rec.labels.get(LABEL_TIER)?.as_str();
    if id.is_empty() || (tier != "main" && tier != "sub") {
        return None;
    }

    let mut kind = rec
        .labels
        .get(LABEL_KIND)
        .cloned()
        .unwrap_or_default();
    if tier == "main" {
        let detected = detect_kind(rec);
        if detected.is_empty() {
            let managed = rec
                .labels
                .get(LABEL_MANAGED)
                .map(String::as_str)
                .unwrap_or("");
            if managed != "1" || kind.is_empty() || rec.reported {
                return None;
            }
        } else if kind.is_empty() {
            kind = detected.to_string();
        }
    }

    let project = rec
        .labels
        .get(LABEL_PROJECT)
        .filter(|s| !s.is_empty())
        .cloned()
        .unwrap_or_else(|| rec.folder().to_string());
    let state = if rec.status_state.is_empty() {
        "starting".to_string()
    } else {
        rec.status_state.clone()
    };

    Some(AgentRecord {
        id: id.to_string(),
        backend: rec.backend_kind().to_string(),
        session: rec.session.clone(),
        scope: rec.scope(),
        tier: tier.to_string(),
        kind,
        profile: rec.labels.get(LABEL_PROFILE).cloned().unwrap_or_default(),
        parent: rec.labels.get(LABEL_PARENT).cloned().unwrap_or_default(),
        terminal: rec.address.clone(),
        project,
        cwd: rec.folder().to_string(),
        state,
        charter: rec.labels.get(LABEL_CHARTER).cloned().unwrap_or_default(),
        doing: rec.labels.get(LABEL_DOING).cloned().unwrap_or_default(),
        description: rec
            .labels
            .get(LABEL_DESCRIPTION)
            .cloned()
            .unwrap_or_default(),
        turn_count: rec.turn,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn slug_and_main_id_rules() {
        assert_eq!(slug("My_Project 2"), "my-project-2");
        assert_eq!(slug("123app"), "w-123app");
        assert_eq!(slug("___"), "w");
        assert_eq!(main_id("/Users/dev/huddle", "claude"), "huddle-claude");
        assert_eq!(main_id("/Users/dev/huddle", "huddle-agy"), "huddle-agy");

        let mut taken = BTreeSet::new();
        taken.insert("huddle-claude".to_string());
        assert_eq!(unique_main_id("huddle-claude", &taken), "huddle-claude-2");
        taken.insert("huddle-claude-2".to_string());
        assert_eq!(unique_main_id("huddle-claude", &taken), "huddle-claude-3");
    }

    #[test]
    fn detect_kind_matches_status_app_and_argv() {
        let mut r = TermRecord {
            state: "live".into(),
            reported: true,
            has_status: true,
            status_app: "claude-code".into(),
            ..Default::default()
        };
        assert_eq!(detect_kind(&r), "claude");
        r.status_app = "antigravity".into();
        assert_eq!(detect_kind(&r), "agy");
        r.status_app = "kimi-code".into();
        assert_eq!(detect_kind(&r), "kimi");
        r.status_app = String::new();
        r.foreground_argv = vec!["/usr/local/bin/codex".into()];
        assert_eq!(detect_kind(&r), "codex");
        r.reported = false;
        assert_eq!(detect_kind(&r), "");
    }
}
