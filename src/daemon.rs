use crate::backend::multi::MultiBackend;
use crate::backend::{sleep_interruptible, Backend};
use crate::command_layer::StartMainOptions;
use crate::hub::{Hub, HubError};
use crate::ipc::{
    self, AgentsResult, AnswerArgs, AskArgs, EmptyResult, FromValue, HerdrEventArgs, MeArgs,
    NameArgs, PeekArgs, PeersArgs, RenameArgs, ReplyArgs, Request, Response, ResultArgs, SendArgs, SpawnArgs,
    StartMainArgs, StatusResult, SteerArgs, TellArgs, ToValue, WaitArgs, OP_AGENTS, OP_ANSWER,
    OP_ASK, OP_CLOSE, OP_HERDR_EVENT, OP_LS, OP_ME, OP_PEEK, OP_RENAME, OP_PEERS, OP_PROFILES, OP_REPLY,
    OP_RESULT, OP_SEND, OP_SPAWN, OP_START_MAIN, OP_STATUS, OP_STEER, OP_STOP, OP_TELL, OP_WAIT,
    VIA_CLI, VIA_RELAY,
};
use crate::mcp::{load_or_create_token, McpServer};
use crate::paths;
use crate::util::{
    install_stop_signal, now_rfc3339, now_unix_secs, pid_exists, stop_signaled,
};
use miniserde::json;
use std::env;
use std::fs::{self, File, OpenOptions};
use std::io::{self, ErrorKind, Read, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{mpsc, Arc, Mutex};
use std::time::{Duration, Instant, SystemTime};

const RELAY_POLL_MS: u64 = 200;
const RELAY_STALE_AGE: Duration = Duration::from_secs(300);
const RELAY_PID_POLL_MS: u64 = 500;

/// Removes terminal/agent identity variables so commands spawned by the daemon
/// (notably `hc send` and `hc run`) are never tagged with an agent's
/// `<hc from="tN">` or parented under whichever terminal launched the daemon.
pub fn scrub_environment() {
    let keys: Vec<String> = env::vars_os()
        .filter_map(|(k, _)| k.into_string().ok())
        .filter(|k| k == "HC_TERMINAL_ID" || k == "HUDDLE_ID" || k.starts_with("HERDR_"))
        .collect();
    for k in keys {
        env::remove_var(k);
    }
}

struct SyncLog {
    file: Mutex<File>,
    mirror_stderr: bool,
}

impl SyncLog {
    fn open(path: &PathBuf) -> Result<Arc<Self>, String> {
        let mut opts = OpenOptions::new();
        opts.create(true).append(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            opts.mode(0o600);
        }
        let file = opts
            .open(path)
            .map_err(|e| format!("open daemon log {}: {e}", path.display()))?;
        let mirror_stderr = !stderr_is_same_file(&file);
        Ok(Arc::new(Self {
            file: Mutex::new(file),
            mirror_stderr,
        }))
    }

    fn write_raw(&self, line: &str) {
        let mut buf = String::with_capacity(line.len() + 1);
        buf.push_str(line);
        if !buf.ends_with('\n') {
            buf.push('\n');
        }
        if let Ok(mut f) = self.file.lock() {
            let _ = f.write_all(buf.as_bytes());
            if self.mirror_stderr {
                let _ = io::stderr().write_all(buf.as_bytes());
            }
        }
    }

    fn daemon_log(&self, msg: &str) {
        self.write_raw(&format!("{} daemon {}", now_rfc3339(), msg));
    }
}

#[cfg(unix)]
fn stderr_is_same_file(log_file: &File) -> bool {
    use std::mem::ManuallyDrop;
    use std::os::unix::fs::MetadataExt;
    use std::os::unix::io::FromRawFd;

    let Ok(log_meta) = log_file.metadata() else {
        return false;
    };
    let stderr_file = ManuallyDrop::new(unsafe { File::from_raw_fd(2) });
    let Ok(err_meta) = stderr_file.metadata() else {
        return false;
    };
    log_meta.dev() == err_meta.dev() && log_meta.ino() == err_meta.ino()
}

#[cfg(not(unix))]
fn stderr_is_same_file(_log_file: &File) -> bool {
    false
}

struct IpcState {
    pid: u32,
    version: String,
    started_at_secs: i64,
    started_at_rfc3339: String,
    socket_path: String,
    mcp_url: String,
    hub: Arc<Hub>,
    log: Arc<dyn Fn(&str) + Send + Sync>,
}

/// Runs the daemon. `service` is set when the OS service manager (launchd,
/// systemd) starts it: that daemon takes over from one a huddle command
/// started on its own, so the service's copy, with its environment, runs.
pub fn run(version: &str, service: bool) -> Result<(), String> {
    scrub_environment();
    install_stop_signal();

    paths::ensure_runtime_dir().map_err(|e| format!("ensure runtime dir: {e}"))?;
    paths::ensure_config_dir().map_err(|e| format!("ensure config dir: {e}"))?;
    let relay_dir = paths::ensure_relay_dir().map_err(|e| format!("ensure relay dir: {e}"))?;

    let lock_path = paths::lock_path()?;
    let lock_file = OpenOptions::new()
        .create(true)
        .write(true)
        .truncate(false)
        .open(&lock_path)
        .map_err(|e| format!("open daemon lock {}: {e}", lock_path.display()))?;
    let mut locked = lock_file.try_lock();
    if service && matches!(locked, Err(std::fs::TryLockError::WouldBlock)) {
        let runtime = paths::runtime_dir()?;
        if let Ok(st) = crate::client::probe_daemon_status(&runtime) {
            let _ = crate::setup::stop_daemon_pid(st.pid, &paths::socket_path()?);
        }
        // A daemon that is still exiting holds the lock for a moment.
        let deadline = Instant::now() + Duration::from_secs(10);
        while matches!(locked, Err(std::fs::TryLockError::WouldBlock)) && Instant::now() < deadline {
            std::thread::sleep(Duration::from_millis(200));
            locked = lock_file.try_lock();
        }
    }
    match locked {
        Ok(()) => {}
        Err(std::fs::TryLockError::WouldBlock) => {
            return Err(format!(
                "huddle daemon is already running (lock held: {})",
                lock_path.display()
            ));
        }
        Err(std::fs::TryLockError::Error(e)) => {
            return Err(format!(
                "acquire daemon lock {}: {e}",
                lock_path.display()
            ));
        }
    }

    let log_path = paths::log_path()?;
    let logger = SyncLog::open(&log_path)?;
    let log_daemon: Arc<dyn Fn(&str) + Send + Sync> = {
        let l = Arc::clone(&logger);
        Arc::new(move |msg: &str| l.daemon_log(msg))
    };
    let log_raw: Arc<dyn Fn(&str) + Send + Sync> = {
        let l = Arc::clone(&logger);
        Arc::new(move |line: &str| l.write_raw(line))
    };

    let port = paths::mcp_port()?;
    let token_path = paths::token_path()?;
    let token = load_or_create_token(&token_path).map_err(|e| format!("load mcp token: {e}"))?;
    let mains_path = paths::mains_path()?;
    let deliveries_path = paths::deliveries_path()?;
    let questions_dir = paths::questions_dir()?;
    let turns_dir = paths::turns_dir()?;
    let results_dir = paths::results_dir()?;
    let ops_dir = paths::ops_dir()?;

    let mcp_server = McpServer::bind(port, token, version.to_string())?;
    let mcp_unblock = mcp_server.unblock_handle();

    let sock_path = paths::socket_path()?;
    let _ = fs::remove_file(&sock_path);

    let unix_ln = {
        use crate::ipc::UnixListener;
        #[cfg(unix)]
        use std::os::unix::fs::PermissionsExt;
        let ln = UnixListener::bind(&sock_path)
            .map_err(|e| format!("listen on unix socket {}: {e}", sock_path.display()))?;
        #[cfg(unix)]
        let _ = fs::set_permissions(&sock_path, fs::Permissions::from_mode(0o600));
        ln
    };

    let stop = Arc::new(AtomicBool::new(false));
    let backend: Arc<dyn Backend> = MultiBackend::new();
    let hub = Hub::new(
        backend,
        mains_path,
        deliveries_path,
        questions_dir,
        turns_dir,
        results_dir,
        ops_dir,
        Arc::clone(&stop),
        Arc::clone(&log_daemon),
    );
    if let Ok(env_sessions) = env::var("HUDDLE_HERDR_SESSION") {
        for part in env_sessions.split(',') {
            let s = part.trim();
            if !s.is_empty() {
                hub.ensure_herdr_session(s);
            }
        }
    }
    let hub_handle = hub.start();

    let pid = std::process::id();
    let started_at_secs = now_unix_secs();
    let started_at_rfc3339 = now_rfc3339();
    let mcp_url = format!("http://127.0.0.1:{port}/mcp");

    let state = Arc::new(IpcState {
        pid,
        version: version.to_string(),
        started_at_secs,
        started_at_rfc3339,
        socket_path: sock_path.display().to_string(),
        mcp_url: mcp_url.clone(),
        hub: Arc::clone(&hub),
        log: Arc::clone(&log_daemon),
    });

    let (err_tx, err_rx) = mpsc::channel::<String>();

    let mcp_handle = {
        let hub_mcp = Arc::clone(&hub);
        let stop_mcp = Arc::clone(&stop);
        let log_mcp = Arc::clone(&log_raw);
        crate::util::spawn_thread(Box::new(move || mcp_server.serve(hub_mcp, stop_mcp, log_mcp)))
    };

    let ipc_handle = {
        let stop_ipc = Arc::clone(&stop);
        let st_ipc = Arc::clone(&state);
        let tx_ipc = err_tx.clone();
        crate::util::spawn_thread(Box::new(move || {
            if let Err(e) = serve_ipc(unix_ln, stop_ipc, st_ipc) {
                let _ = tx_ipc.send(format!("ipc socket server: {e}"));
            }
        }))
    };

    let relay_handle = {
        let stop_relay = Arc::clone(&stop);
        let st_relay = Arc::clone(&state);
        let dir_relay = relay_dir.clone();
        crate::util::spawn_thread(Box::new(move || serve_relay(dir_relay, stop_relay, st_relay)))
    };

    log_daemon(&format!(
        "started pid={pid} version={version} sock={} relay={} mcp={mcp_url}",
        sock_path.display(),
        relay_dir.display()
    ));

    let mut run_err: Option<String> = None;
    loop {
        if stop_signaled() || stop.load(Ordering::Relaxed) {
            break;
        }
        match err_rx.recv_timeout(Duration::from_millis(100)) {
            Ok(e) => {
                run_err = Some(e);
                break;
            }
            Err(mpsc::RecvTimeoutError::Timeout) => {}
            Err(mpsc::RecvTimeoutError::Disconnected) => break,
        }
    }

    stop.store(true, Ordering::SeqCst);
    hub.wake_all_deliveries();
    hub.wake_all_sub_turns();
    hub.wake_all_ops();
    mcp_unblock.unblock();

    let _ = ipc::UnixStream::connect(&sock_path);
    let _ = ipc_handle.join();
    let _ = fs::remove_file(&sock_path);
    let _ = relay_handle.join();
    let _ = mcp_handle.join();
    let _ = hub_handle.join();

    log_daemon(&format!("stopped pid={pid}"));
    drop(lock_file);

    match run_err {
        Some(e) => Err(e),
        None => Ok(()),
    }
}

fn is_long_wait_op(op: &str) -> bool {
    matches!(op, OP_ASK | OP_SPAWN | OP_SEND | OP_WAIT)
}

fn serve_ipc(
    ln: ipc::UnixListener,
    stop: Arc<AtomicBool>,
    state: Arc<IpcState>,
) -> io::Result<()> {
    for conn_res in ln.incoming() {
        if stop.load(Ordering::Relaxed) {
            break;
        }
        match conn_res {
            Ok(stream) => {
                let st = Arc::clone(&state);
                let stop_conn = Arc::clone(&stop);
                crate::util::spawn_thread(Box::new(move || handle_ipc_conn(stream, st, stop_conn)));
            }
            Err(e) => {
                if stop.load(Ordering::Relaxed) {
                    break;
                }
                return Err(e);
            }
        }
    }
    Ok(())
}

fn handle_ipc_conn(mut stream: ipc::UnixStream, state: Arc<IpcState>, _stop: Arc<AtomicBool>) {
    let _ = stream.set_read_timeout(Some(Duration::from_secs(10)));
    let read_stream = match stream.try_clone() {
        Ok(s) => s,
        Err(_) => return,
    };
    let req = match ipc::read_request(read_stream) {
        Ok(r) => r,
        Err(e) if e == "EOF" => return,
        Err(e) => {
            let _ = ipc::write_message(&mut stream, &Response::err("bad_request", e));
            return;
        }
    };
    #[cfg(windows)]
    if req.op == "_shutdown" {
        let response = if matches!(req.args, Some(json::Value::String(ref p)) if p == &state.pid.to_string()) {
            _stop.store(true, Ordering::SeqCst);
            Response::ok(&())
        } else {
            Response::err("refused", "daemon pid changed")
        };
        let _ = ipc::write_message(&mut stream, &response);
        return;
    }
    let _ = stream.set_read_timeout(None);

    let req_cancel = Arc::new(AtomicBool::new(false));
    let done = Arc::new(AtomicBool::new(false));

    // Detect client disconnect during long synchronous waits (ask, etc.).
    let watcher = if is_long_wait_op(&req.op) {
        stream.try_clone().ok().map(|mut watch_stream| {
            let cancel_c = Arc::clone(&req_cancel);
            let done_c = Arc::clone(&done);
            crate::util::spawn_thread(Box::new(move || {
                let _ = watch_stream.set_read_timeout(Some(Duration::from_millis(250)));
                let mut buf = [0u8; 1];
                while !done_c.load(Ordering::Relaxed) {
                    match watch_stream.read(&mut buf) {
                        Ok(0) => {
                            cancel_c.store(true, Ordering::SeqCst);
                            break;
                        }
                        Ok(_) => {}
                        Err(e)
                            if matches!(
                                e.kind(),
                                ErrorKind::WouldBlock
                                    | ErrorKind::TimedOut
                                    | ErrorKind::Interrupted
                            ) => {}
                        Err(_) => {
                            cancel_c.store(true, Ordering::SeqCst);
                            break;
                        }
                    }
                }
            }))
        })
    } else {
        None
    };

    let resp = dispatch_ipc(req, &state, &req_cancel);
    done.store(true, Ordering::SeqCst);
    if !req_cancel.load(Ordering::Relaxed) {
        let _ = stream.set_write_timeout(Some(Duration::from_secs(10)));
        let _ = ipc::write_message(&mut stream, &resp);
    }
    drop(stream);
    if let Some(w) = watcher {
        let _ = w.join();
    }
}

// --- File-based relay server (port of internal/daemon/relay.go) ---

fn serve_relay(relay_dir: PathBuf, stop: Arc<AtomicBool>, state: Arc<IpcState>) {
    let mut last_sweep = Instant::now();
    loop {
        scan_relay_once(&relay_dir, &stop, &state);
        if last_sweep.elapsed() > Duration::from_secs(30) {
            sweep_stale_relay_files(&relay_dir, RELAY_STALE_AGE);
            last_sweep = Instant::now();
        }
        if !sleep_interruptible(&stop, RELAY_POLL_MS) {
            return;
        }
    }
}

fn scan_relay_once(relay_dir: &Path, stop: &Arc<AtomicBool>, state: &Arc<IpcState>) {
    let Ok(entries) = fs::read_dir(relay_dir) else {
        return;
    };
    for entry in entries.flatten() {
        let name = entry.file_name().to_string_lossy().into_owned();
        if name.starts_with('.') || !name.ends_with(".req.json") {
            continue;
        }
        if entry.file_type().is_ok_and(|ft| ft.is_dir()) {
            continue;
        }
        let id = name.trim_end_matches(".req.json");
        if id.is_empty() {
            continue;
        }
        let req_path = relay_dir.join(&name);
        let run_path = relay_dir.join(format!("{id}.req.run"));
        if fs::rename(&req_path, &run_path).is_err() {
            continue;
        }
        let dir_c = relay_dir.to_path_buf();
        let id_c = id.to_string();
        let stop_c = Arc::clone(stop);
        let st_c = Arc::clone(state);
        crate::util::spawn_thread(Box::new(move || {
            handle_relay_request(&dir_c, &id_c, &run_path, &stop_c, &st_c)
        }));
    }
}

fn handle_relay_request(
    relay_dir: &Path,
    id: &str,
    run_path: &Path,
    stop: &Arc<AtomicBool>,
    state: &IpcState,
) {
    let raw = match fs::read_to_string(run_path) {
        Ok(s) => {
            let _ = fs::remove_file(run_path);
            s
        }
        Err(_) => {
            let _ = fs::remove_file(run_path);
            return;
        }
    };

    let mut req: Request = match json::from_str::<json::Value>(raw.trim())
        .map_err(|e| e.to_string())
        .and_then(|v| Request::from_value(Some(v)))
    {
        Ok(r) => r,
        Err(e) => {
            write_relay_response(relay_dir, id, &Response::err("bad_request", e));
            return;
        }
    };
    req.via = Some(VIA_RELAY.to_string());

    let from_term = {
        let pane = req.from.env_val("HERDR_PANE_ID");
        if !pane.is_empty() {
            pane
        } else {
            req.from.env_val("HC_TERMINAL_ID")
        }
    };
    (state.log)(&format!(
        "relay op={} from_term={from_term} pid={}",
        req.op, req.from.pid
    ));

    let req_cancel = Arc::new(AtomicBool::new(false));
    let done = Arc::new(AtomicBool::new(false));

    // Cancel long-wait relayed requests (such as waiting `ask`) if the caller PID exits
    // so waiters unregister and replies are delivered asynchronously as messages.
    let pid_watcher = if is_long_wait_op(&req.op) && req.from.pid > 0 {
        let caller_pid = req.from.pid;
        let op_name = req.op.clone();
        let cancel_c = Arc::clone(&req_cancel);
        let done_c = Arc::clone(&done);
        let stop_c = Arc::clone(stop);
        let log_c = Arc::clone(&state.log);
        Some(crate::util::spawn_thread(Box::new(move || {
            while !done_c.load(Ordering::Relaxed) && !stop_c.load(Ordering::Relaxed) {
                if !pid_exists(caller_pid) {
                    (log_c)(&format!(
                        "relay caller pid={caller_pid} exited during op={op_name}; cancelling wait"
                    ));
                    cancel_c.store(true, Ordering::SeqCst);
                    return;
                }
                if !sleep_interruptible(&done_c, RELAY_PID_POLL_MS) {
                    return;
                }
            }
        })))
    } else {
        None
    };

    let resp = dispatch_ipc(req, state, &req_cancel);
    done.store(true, Ordering::SeqCst);
    if let Some(w) = pid_watcher {
        let _ = w.join();
    }
    if req_cancel.load(Ordering::Relaxed) || stop.load(Ordering::Relaxed) {
        return;
    }
    write_relay_response(relay_dir, id, &resp);
}

fn write_relay_response(relay_dir: &Path, id: &str, resp: &Response) {
    let mut data = json::to_string(&resp.to_value());
    data.push('\n');
    let tmp_path = relay_dir.join(format!(".{id}.resp.tmp"));
    let resp_path = relay_dir.join(format!("{id}.resp.json"));
    let mut opts = OpenOptions::new();
    opts.create(true).write(true).truncate(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    let Ok(mut f) = opts.open(&tmp_path) else {
        return;
    };
    if f.write_all(data.as_bytes()).is_err() {
        let _ = fs::remove_file(&tmp_path);
        return;
    }
    drop(f);
    if fs::rename(&tmp_path, &resp_path).is_err() {
        let _ = fs::remove_file(&tmp_path);
    }
}

fn sweep_stale_relay_files(relay_dir: &Path, max_age: Duration) {
    let Ok(entries) = fs::read_dir(relay_dir) else {
        return;
    };
    let now = SystemTime::now();
    for entry in entries.flatten() {
        if entry.file_type().is_ok_and(|ft| ft.is_dir()) {
            continue;
        }
        let name = entry.file_name().to_string_lossy().into_owned();
        if !(name.ends_with(".resp.json")
            || name.ends_with(".req.run")
            || name.ends_with(".req.tmp")
            || name.ends_with(".resp.tmp"))
        {
            continue;
        }
        if let Ok(meta) = entry.metadata() {
            if let Ok(modified) = meta.modified() {
                if now.duration_since(modified).is_ok_and(|age| age > max_age) {
                    let _ = fs::remove_file(relay_dir.join(name));
                }
            }
        }
    }
}

// --- IPC Dispatch ---

fn dispatch_ipc(req: Request, state: &IpcState, cancel: &AtomicBool) -> Response {
    let via = req.via.as_deref().filter(|s| !s.is_empty()).unwrap_or(VIA_CLI);
    state.hub.learn_caller_session(&req.from);

    match req.op.as_str() {
        OP_STATUS => {
            let uptime = (now_unix_secs() - state.started_at_secs).max(0);
            let res = StatusResult {
                pid: state.pid,
                version: state.version.clone(),
                started_at: state.started_at_rfc3339.clone(),
                uptime_seconds: uptime,
                socket_path: state.socket_path.clone(),
                mcp_url: state.mcp_url.clone(),
            };
            Response::ok(&res)
        }
        OP_AGENTS => match state.hub.list_terminals() {
            Ok(agents) => Response::ok(&AgentsResult { agents }),
            Err(HubError::Refused(m)) => Response::err("refused", m),
            Err(HubError::Cancelled) => Response::err("cancelled", "cancelled"),
            Err(HubError::Internal(m)) => Response::err("backend_error", m),
        },
        OP_PROFILES => match state.hub.profiles() {
            Ok(res) => Response::ok(&res),
            Err(e) => map_hub_error(e),
        },
        OP_SPAWN => {
            let args: SpawnArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.spawn(&req.from, args, cancel) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_SEND => {
            let args: SendArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.send_sub(&req.from, args, cancel) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_WAIT => {
            let args: WaitArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.wait_sub(&req.from, args, cancel) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_RESULT => {
            let args: ResultArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.result_sub(&req.from, args) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_STEER => {
            let args: SteerArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.steer_sub(&req.from, args, cancel) {
                Ok(()) => Response::ok(&EmptyResult {}),
                Err(e) => map_hub_error(e),
            }
        }
        OP_STOP => {
            let args: NameArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.stop_sub(&req.from, &args.name) {
                Ok(()) => Response::ok(&EmptyResult {}),
                Err(e) => map_hub_error(e),
            }
        }
        OP_PEEK => {
            let args: PeekArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.peek_sub(&req.from, args) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_ANSWER => {
            let args: AnswerArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.answer_sub(&req.from, args, cancel) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_ME => {
            let args: MeArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.me(&req.from, args) {
                Ok(rec) => Response::ok(&rec),
                Err(e) => map_hub_error(e),
            }
        }
        OP_RENAME => {
            let args: RenameArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.rename(&req.from, args) {
                Ok(rec) => Response::ok(&rec),
                Err(e) => map_hub_error(e),
            }
        }
        OP_PEERS => {
            let args: PeersArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            let query = args.query.unwrap_or_default();
            match state.hub.peers(&req.from, &query) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_TELL => {
            let args: TellArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.tell(&req.from, via, args) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_ASK => {
            let args: AskArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.ask(&req.from, via, args, cancel) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_REPLY => {
            let args: ReplyArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.reply(&req.from, via, args) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_CLOSE => {
            let args: NameArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.close(&req.from, &args.name) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_LS => match state.hub.list_subs(&req.from) {
            Ok(res) => Response::ok(&res),
            Err(e) => map_hub_error(e),
        },
        OP_START_MAIN => {
            let args: StartMainArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            let opts = StartMainOptions {
                cli: args.cli.unwrap_or_default(),
                profile: args.profile.unwrap_or_default(),
                backend: args.backend.unwrap_or_default(),
                session: args.session.unwrap_or_default(),
                dir: args.dir.unwrap_or_default(),
                prompt: args.prompt.unwrap_or_default(),
                name: args.name.unwrap_or_default(),
                from_mcp: false,
                caller_label: String::new(),
            };
            match state.hub.start_main(&req.from, opts) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        OP_HERDR_EVENT => {
            let args: HerdrEventArgs = match decode_args(&req.args) {
                Ok(a) => a,
                Err(e) => return Response::err("bad_request", e),
            };
            match state.hub.handle_herdr_hook(&req.from, args) {
                Ok(()) => Response::ok(&EmptyResult {}),
                Err(e) => map_hub_error(e),
            }
        }
        other => Response::err("unknown_op", format!("unknown operation {other:?}")),
    }
}

fn decode_args<T: FromValue>(raw: &Option<json::Value>) -> Result<T, String> {
    T::from_value(raw.clone())
}

fn map_hub_error(err: HubError) -> Response {
    match err {
        HubError::Refused(m) => Response::err("refused", m),
        HubError::Cancelled => Response::err("cancelled", "cancelled"),
        HubError::Internal(m) => Response::err("internal_error", m),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::thread;
    use crate::backend::{BackendError, Event, RunOptions, TermRecord, KIND_HC};
    use crate::ipc::FromInfo;
    use crate::util::random_hex;
    use std::collections::BTreeMap;
    use std::process::{Command, Stdio};

    struct RelayFakeBackend {
        terms: Mutex<BTreeMap<String, TermRecord>>,
        delivered: Mutex<Vec<String>>,
    }

    impl Backend for RelayFakeBackend {
        fn list_detailed(&self) -> Result<Vec<TermRecord>, BackendError> {
            Ok(self.terms.lock().unwrap().values().cloned().collect())
        }
        fn get(&self, addr: &str) -> Result<TermRecord, BackendError> {
            self.terms
                .lock()
                .unwrap()
                .get(addr)
                .cloned()
                .ok_or_else(|| BackendError::NotFound(addr.into()))
        }
        fn set_labels(
            &self,
            addr: &str,
            labels: &BTreeMap<String, String>,
        ) -> Result<(), BackendError> {
            let mut m = self.terms.lock().unwrap();
            let rec = m
                .get_mut(addr)
                .ok_or_else(|| BackendError::NotFound(addr.into()))?;
            for (k, v) in labels {
                if v.is_empty() {
                    rec.labels.remove(k);
                } else {
                    rec.labels.insert(k.clone(), v.clone());
                }
            }
            Ok(())
        }
        fn read(&self, _addr: &str, _lines: usize) -> Result<String, BackendError> {
            Ok("❯ \n".into())
        }
        fn read_ansi(&self, _addr: &str) -> Result<String, BackendError> {
            Ok("❯ \n".into())
        }
        fn send(&self, _addr: &str, text: &str, _if_status: &str) -> Result<(), BackendError> {
            self.delivered.lock().unwrap().push(text.to_string());
            Ok(())
        }
        fn send_force(&self, addr: &str, text: &str) -> Result<(), BackendError> {
            self.send(addr, text, "")
        }
        fn keys(&self, _addr: &str, _keys: &[&str]) -> Result<(), BackendError> {
            Ok(())
        }
        fn interrupt(&self, _addr: &str) -> Result<(), BackendError> {
            Ok(())
        }
        fn kill(&self, _addr: &str) -> Result<(), BackendError> {
            Ok(())
        }
        fn remove(&self, _addr: &str) -> Result<(), BackendError> {
            Ok(())
        }
        fn run(&self, opts: &RunOptions) -> Result<TermRecord, BackendError> {
            Ok(TermRecord {
                address: format!("spawn-{}", opts.name),
                ..Default::default()
            })
        }
        fn watch_events(
            &self,
            stop: Arc<AtomicBool>,
            _on_event: Arc<dyn Fn(Event) + Send + Sync>,
        ) -> Result<(), BackendError> {
            while !stop.load(Ordering::Relaxed) {
                thread::sleep(Duration::from_millis(20));
            }
            Ok(())
        }
    }

    #[test]
    fn relayed_ask_cancels_when_caller_pid_exits() {
        let dir = env::temp_dir().join(format!("huddle-relay-test-{}", random_hex(4)));
        let relay_dir = dir.join("relay");
        fs::create_dir_all(&relay_dir).unwrap();

        let mut terms = BTreeMap::new();
        terms.insert(
            "t1".into(),
            TermRecord {
                backend: KIND_HC.into(),
                address: "t1".into(),
                raw_address: "t1".into(),
                state: "live".into(),
                reported: true,
                has_status: true,
                status_app: "codex".into(),
                status_state: "idle".into(),
                cwd: dir.join("api").display().to_string(),
                ..Default::default()
            },
        );
        terms.insert(
            "t2".into(),
            TermRecord {
                backend: KIND_HC.into(),
                address: "t2".into(),
                raw_address: "t2".into(),
                state: "live".into(),
                reported: true,
                has_status: true,
                status_app: "claude-code".into(),
                status_state: "idle".into(),
                cwd: dir.join("db").display().to_string(),
                ..Default::default()
            },
        );
        let fb = Arc::new(RelayFakeBackend {
            terms: Mutex::new(terms),
            delivered: Mutex::new(Vec::new()),
        });

        let stop = Arc::new(AtomicBool::new(false));
        let hub = Hub::new(
            fb.clone(),
            dir.join("mains.json"),
            dir.join("deliveries.json"),
            dir.join("questions"),
            dir.join("turns"),
            dir.join("results"),
            dir.join("ops"),
            Arc::clone(&stop),
            Arc::new(|_| {}),
        );
        let hub_h = hub.start();

        #[cfg(unix)]
        let mut sleeper = Command::new("sleep");
        #[cfg(unix)]
        sleeper.arg("0.3");
        #[cfg(windows)]
        let mut sleeper = Command::new("powershell.exe");
        #[cfg(windows)]
        sleeper.args(["-NoProfile", "-Command", "Start-Sleep -Milliseconds 300"]);
        let mut child = sleeper
            .stdin(Stdio::null())
            .spawn()
            .expect("spawn sleep");
        let asker_pid = child.id();

        let mut env_map = BTreeMap::new();
        env_map.insert("HC_TERMINAL_ID".into(), "t1".into());
        let asker = FromInfo {
            pid: std::process::id(),
            cwd: None,
            env: Some(env_map.clone()),
        };
        hub.me(
            &asker,
            MeArgs {
                name: Some("api-codex".into()),
                doing: Some("checking the schema".into()),
                charter: None,
            },
        )
        .expect("introduce the asker");
        let args_val = AskArgs {
            to: "db-claude".into(),
            text: "schema version?".into(),
            no_wait: None,
            timeout_seconds: None,
            replace: None,
        }
        .to_value();
        let req = Request {
            op: OP_ASK.into(),
            args: Some(args_val),
            from: FromInfo {
                pid: asker_pid,
                cwd: None,
                env: Some(env_map),
            },
            via: Some(VIA_RELAY.into()),
        };
        let run_path = relay_dir.join("r1.req.run");
        fs::write(&run_path, json::to_string(&req.to_value())).unwrap();

        let state = Arc::new(IpcState {
            pid: 1,
            version: "2.0.0".into(),
            started_at_secs: 0,
            started_at_rfc3339: String::new(),
            socket_path: String::new(),
            mcp_url: String::new(),
            hub: Arc::clone(&hub),
            log: Arc::new(|_| {}),
        });

        let relay_dir_c = relay_dir.clone();
        let run_path_c = run_path.clone();
        let stop_c = Arc::clone(&stop);
        let state_c = Arc::clone(&state);
        let h = thread::spawn(move || {
            handle_relay_request(&relay_dir_c, "r1", &run_path_c, &stop_c, &state_c);
        });

        let _ = child.wait();
        h.join().expect("relay handler exits after caller PID disappears");

        // Find persisted question and reply from t2 (db-claude).
        let q_entries: Vec<_> = fs::read_dir(dir.join("questions"))
            .unwrap()
            .flatten()
            .collect();
        assert_eq!(q_entries.len(), 1);
        let fname = q_entries[0].file_name().to_string_lossy().into_owned();
        let qid = fname.trim_end_matches(".json").to_string();

        let mut t2_env = BTreeMap::new();
        t2_env.insert("HC_TERMINAL_ID".into(), "t2".into());
        hub.reply(
            &FromInfo {
                pid: 2,
                cwd: None,
                env: Some(t2_env),
            },
            VIA_CLI,
            ReplyArgs {
                id: qid,
                text: "v42".into(),
            },
        )
        .unwrap();

        let dl = Instant::now() + Duration::from_secs(3);
        while Instant::now() < dl {
            if fb.delivered.lock().unwrap().len() >= 2 {
                break;
            }
            thread::sleep(Duration::from_millis(40));
        }
        let delivered = fb.delivered.lock().unwrap().clone();
        assert!(
            delivered.len() >= 2,
            "expected async reply delivery after caller PID exited, got {}",
            delivered.len()
        );
        assert!(delivered.iter().any(|m| m.contains("v42")));

        stop.store(true, Ordering::SeqCst);
        hub.wake_all_deliveries();
        let _ = hub_h.join();
        let _ = fs::remove_dir_all(&dir);
    }
}
