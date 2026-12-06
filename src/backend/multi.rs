use crate::backend::hc::{find_hc, HcBackend};
use crate::backend::herdr::{find_herdr, HerdrBackend};
use crate::backend::{
    obj_bool, obj_str, parse_herdr_addr, sleep_interruptible, Backend, BackendError, Event,
    HerdrSessionInfo, RunOptions, TermRecord, KIND_HC, KIND_HERDR,
};
use miniserde::json::{self, Value};
use std::collections::{BTreeMap, BTreeSet};
use std::path::PathBuf;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, Instant};

const HERDR_SESSION_LIST_TTL: Duration = Duration::from_secs(3);
const HERDR_DISCOVERY_MS: u64 = 10_000;

struct WatchState {
    stop: Option<Arc<AtomicBool>>,
    handler: Option<Arc<dyn Fn(Event) + Send + Sync>>,
    watching: BTreeSet<String>,
}

struct SessionListCache {
    at: Option<Instant>,
    items: Vec<HerdrSessionInfo>,
}

struct HerdrPool {
    bin: PathBuf,
    sessions: RwLock<BTreeMap<String, Arc<HerdrBackend>>>,
    watch: Mutex<WatchState>,
    list_cache: Mutex<SessionListCache>,
}

impl HerdrPool {
    fn new(bin: PathBuf) -> Arc<Self> {
        Arc::new(Self {
            bin,
            sessions: RwLock::new(BTreeMap::new()),
            watch: Mutex::new(WatchState {
                stop: None,
                handler: None,
                watching: BTreeSet::new(),
            }),
            list_cache: Mutex::new(SessionListCache {
                at: None,
                items: Vec::new(),
            }),
        })
    }

    fn ensure_session(self: &Arc<Self>, session: &str) -> bool {
        let name = session.trim();
        if name.is_empty() {
            return false;
        }
        let (h, newly_added) = {
            let mut map = self.sessions.write().unwrap();
            if let Some(existing) = map.get(name) {
                (Arc::clone(existing), false)
            } else {
                let created = Arc::new(HerdrBackend::new(self.bin.clone(), name));
                map.insert(name.to_string(), Arc::clone(&created));
                (created, true)
            }
        };
        self.start_watcher_if_running(name, h);
        newly_added
    }

    fn start_watcher_if_running(self: &Arc<Self>, session: &str, h: Arc<HerdrBackend>) {
        let (stop, handler) = {
            let mut ws = self.watch.lock().unwrap();
            let (Some(stop), Some(handler)) = (ws.stop.clone(), ws.handler.clone()) else {
                return;
            };
            if !ws.watching.insert(session.to_string()) {
                return;
            }
            (stop, handler)
        };
        let pool = Arc::clone(self);
        let sess_owned = session.to_string();
        crate::util::spawn_thread(Box::new(move || {
            let _ = h.watch_events(stop, handler);
            if let Ok(mut ws) = pool.watch.lock() {
                ws.watching.remove(&sess_owned);
            }
        }));
    }

    fn session_list(self: &Arc<Self>) -> Vec<HerdrSessionInfo> {
        let (cached, fresh) = {
            let guard = self.list_cache.lock().unwrap();
            let fresh = guard
                .at
                .is_some_and(|t| t.elapsed() < HERDR_SESSION_LIST_TTL);
            (guard.items.clone(), fresh)
        };
        if fresh {
            return cached;
        }
        let res = run_herdr_session_list(&self.bin);
        let items = {
            let mut guard = self.list_cache.lock().unwrap();
            guard.at = Some(Instant::now());
            match res {
                Ok(infos) => {
                    guard.items = infos.clone();
                    infos
                }
                Err(_) => guard.items.clone(),
            }
        };
        for info in &items {
            if info.running {
                self.ensure_session(&info.name);
            }
        }
        items
    }

    fn backend_for(self: &Arc<Self>, session: &str) -> Result<Arc<HerdrBackend>, BackendError> {
        let s = session.trim();
        let name = if s.is_empty() { "default" } else { s };
        self.ensure_session(name);
        self.sessions
            .read()
            .unwrap()
            .get(name)
            .cloned()
            .ok_or_else(|| BackendError::Other(format!("herdr session {name:?} unavailable")))
    }
}

pub struct MultiBackend {
    hc: Option<HcBackend>,
    herdr: Option<Arc<HerdrPool>>,
}

impl MultiBackend {
    pub fn new() -> Arc<Self> {
        let hc = find_hc().ok().map(HcBackend::with_bin);
        let herdr = find_herdr().ok().map(HerdrPool::new);
        Arc::new(Self { hc, herdr })
    }

    fn route_herdr(&self, session: &str) -> Result<Arc<HerdrBackend>, BackendError> {
        match self.herdr {
            Some(ref pool) => pool.backend_for(session),
            None => Err(BackendError::Other("herdr executable not found".into())),
        }
    }

    fn route_hc(&self) -> Result<&HcBackend, BackendError> {
        self.hc
            .as_ref()
            .ok_or_else(|| BackendError::Other("hc executable not found".into()))
    }
}

fn run_herdr_session_list(bin: &PathBuf) -> Result<Vec<HerdrSessionInfo>, String> {
    let out = Command::new(bin)
        .args(["session", "list", "--json"])
        .stdin(Stdio::null())
        .output()
        .map_err(|e| format!("herdr session list: {e}"))?;
    if !out.status.success() {
        return Err(String::from_utf8_lossy(&out.stderr).trim().to_string());
    }
    let raw = String::from_utf8_lossy(&out.stdout);
    let Value::Object(root) =
        json::from_str::<Value>(raw.trim()).map_err(|e| format!("parse session list: {e}"))?
    else {
        return Ok(Vec::new());
    };
    let Some(Value::Array(arr)) = root.get("sessions") else {
        return Ok(Vec::new());
    };
    let mut infos = Vec::with_capacity(arr.len());
    for v in arr.iter() {
        if let Value::Object(o) = v {
            let name = obj_str(o, "name").unwrap_or_default().trim().to_string();
            if !name.is_empty() {
                infos.push(HerdrSessionInfo {
                    name,
                    running: obj_bool(o, "running").unwrap_or(false),
                    default: obj_bool(o, "default").unwrap_or(false),
                });
            }
        }
    }
    infos.sort_by(|a, b| b.default.cmp(&a.default).then_with(|| a.name.cmp(&b.name)));
    Ok(infos)
}

impl Backend for MultiBackend {
    fn ensure_herdr_session(&self, session: &str) -> bool {
        match self.herdr {
            Some(ref pool) => pool.ensure_session(session),
            None => false,
        }
    }

    fn herdr_session_list(&self) -> Vec<HerdrSessionInfo> {
        match self.herdr {
            Some(ref pool) => pool.session_list(),
            None => Vec::new(),
        }
    }

    fn has_hc(&self) -> bool {
        self.hc.is_some()
    }

    fn has_herdr(&self) -> bool {
        self.herdr.is_some()
    }

    fn default_backend(&self) -> &'static str {
        if self.hc.is_some() {
            KIND_HC
        } else if self.herdr.is_some() {
            KIND_HERDR
        } else {
            KIND_HC
        }
    }

    fn herdr_sessions(&self) -> Vec<String> {
        match self.herdr {
            Some(ref pool) => pool.sessions.read().unwrap().keys().cloned().collect(),
            None => Vec::new(),
        }
    }

    fn list_detailed(&self) -> Result<Vec<TermRecord>, BackendError> {
        let mut all = Vec::new();
        let mut last_err: Option<BackendError> = None;
        let mut any_ok = false;

        if let Some(ref hc) = self.hc {
            match hc.list_detailed() {
                Ok(mut recs) => {
                    all.append(&mut recs);
                    any_ok = true;
                }
                Err(e) => last_err = Some(e),
            }
        }

        if let Some(ref pool) = self.herdr {
            pool.session_list();
            let herdrs: Vec<Arc<HerdrBackend>> =
                pool.sessions.read().unwrap().values().cloned().collect();
            for h in herdrs {
                match h.list_detailed() {
                    Ok(mut recs) => {
                        all.append(&mut recs);
                        any_ok = true;
                    }
                    Err(e) => last_err = Some(e),
                }
            }
        }

        if !any_ok {
            if let Some(e) = last_err {
                return Err(e);
            }
        }
        Ok(all)
    }

    fn get(&self, addr: &str) -> Result<TermRecord, BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.get(addr);
        }
        self.route_hc()?.get(addr)
    }

    fn set_labels(
        &self,
        addr: &str,
        labels: &BTreeMap<String, String>,
    ) -> Result<(), BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.set_labels(addr, labels);
        }
        self.route_hc()?.set_labels(addr, labels)
    }

    fn read(&self, addr: &str, lines: usize) -> Result<String, BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.read(addr, lines);
        }
        self.route_hc()?.read(addr, lines)
    }

    fn read_ansi(&self, addr: &str) -> Result<String, BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.read_ansi(addr);
        }
        self.route_hc()?.read_ansi(addr)
    }

    fn send(&self, addr: &str, text: &str, if_status: &str) -> Result<(), BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.send(addr, text, if_status);
        }
        self.route_hc()?.send(addr, text, if_status)
    }

    fn send_force(&self, addr: &str, text: &str) -> Result<(), BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.send_force(addr, text);
        }
        self.route_hc()?.send_force(addr, text)
    }

    fn keys(&self, addr: &str, keys: &[&str]) -> Result<(), BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.keys(addr, keys);
        }
        self.route_hc()?.keys(addr, keys)
    }

    fn interrupt(&self, addr: &str) -> Result<(), BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.interrupt(addr);
        }
        self.route_hc()?.interrupt(addr)
    }

    fn kill(&self, addr: &str) -> Result<(), BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.kill(addr);
        }
        self.route_hc()?.kill(addr)
    }

    fn remove(&self, addr: &str) -> Result<(), BackendError> {
        if let Some((sess, _)) = parse_herdr_addr(addr) {
            return self.route_herdr(sess)?.remove(addr);
        }
        self.route_hc()?.remove(addr)
    }

    fn run(&self, opts: &RunOptions) -> Result<TermRecord, BackendError> {
        let kind = if !opts.backend.is_empty() {
            opts.backend.as_str()
        } else if self.hc.is_some() {
            KIND_HC
        } else if self.herdr.is_some() {
            KIND_HERDR
        } else {
            KIND_HC
        };
        if kind == KIND_HERDR {
            return self.route_herdr(&opts.session)?.run(opts);
        }
        self.route_hc()?.run(opts)
    }

    fn watch_events(
        &self,
        stop: Arc<AtomicBool>,
        on_event: Arc<dyn Fn(Event) + Send + Sync>,
    ) -> Result<(), BackendError> {
        if let Some(ref pool) = self.herdr {
            {
                let mut ws = pool.watch.lock().unwrap();
                ws.stop = Some(Arc::clone(&stop));
                ws.handler = Some(Arc::clone(&on_event));
                ws.watching.clear();
            }

            let existing: Vec<(String, Arc<HerdrBackend>)> = pool
                .sessions
                .read()
                .unwrap()
                .iter()
                .map(|(k, v)| (k.clone(), Arc::clone(v)))
                .collect();
            for (sess, h) in existing {
                pool.start_watcher_if_running(&sess, h);
            }

            // Pick up herdr sessions started later, even while nobody asks for agents.
            let disc_pool = Arc::clone(pool);
            let disc_stop = Arc::clone(&stop);
            crate::util::spawn_thread(Box::new(move || {
                while !disc_stop.load(Ordering::Relaxed) {
                    disc_pool.session_list();
                    if !sleep_interruptible(&disc_stop, HERDR_DISCOVERY_MS) {
                        break;
                    }
                }
            }));
        }

        match self.hc {
            None => {
                while !stop.load(Ordering::Relaxed) {
                    sleep_interruptible(&stop, 500);
                }
                Ok(())
            }
            Some(ref hc) => {
                while !stop.load(Ordering::Relaxed) {
                    let _ = hc.watch_events(Arc::clone(&stop), Arc::clone(&on_event));
                    if !sleep_interruptible(&stop, 1000) {
                        break;
                    }
                }
                Ok(())
            }
        }
    }
}
