use crate::backend::hc::HcBackend;
use crate::backend::Backend;
use crate::hub::{Hub, HubError};
use crate::ipc::{
    self, AgentsResult, MeArgs, PeersArgs, Request, Response, StatusResult, OP_AGENTS, OP_ME,
    OP_PEERS, OP_PROFILES, OP_STATUS,
};
use crate::mcp::{load_or_create_token, McpServer};
use crate::paths;
use crate::util::{now_rfc3339, now_unix_secs};
use miniserde::json;
use std::env;
use std::fs::{self, File, OpenOptions};
use std::io::{self, Write};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{mpsc, Arc, Mutex};
use std::thread;
use std::time::Duration;

#[cfg(unix)]
mod sig {
    use std::sync::atomic::{AtomicBool, Ordering};

    static SIGNALED: AtomicBool = AtomicBool::new(false);
    const SIGINT: i32 = 2;
    const SIGTERM: i32 = 15;

    extern "C" {
        fn signal(sig: i32, handler: extern "C" fn(i32)) -> usize;
    }

    extern "C" fn handle_signal(_sig: i32) {
        SIGNALED.store(true, Ordering::SeqCst);
    }

    pub fn install() {
        SIGNALED.store(false, Ordering::SeqCst);
        unsafe {
            signal(SIGINT, handle_signal);
            signal(SIGTERM, handle_signal);
        }
    }

    pub fn triggered() -> bool {
        SIGNALED.load(Ordering::SeqCst)
    }
}

#[cfg(not(unix))]
mod sig {
    pub fn install() {}
    pub fn triggered() -> bool {
        false
    }
}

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
}

pub fn run(version: &str) -> Result<(), String> {
    scrub_environment();
    sig::install();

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
    match lock_file.try_lock() {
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

    let mcp_server = McpServer::bind(port, token, version.to_string())?;
    let mcp_unblock = mcp_server.unblock_handle();

    let sock_path = paths::socket_path()?;
    let _ = fs::remove_file(&sock_path);

    #[cfg(unix)]
    let unix_ln = {
        use std::os::unix::fs::PermissionsExt;
        use std::os::unix::net::UnixListener;
        let ln = UnixListener::bind(&sock_path)
            .map_err(|e| format!("listen on unix socket {}: {e}", sock_path.display()))?;
        let _ = fs::set_permissions(&sock_path, fs::Permissions::from_mode(0o600));
        ln
    };

    let backend: Arc<dyn Backend> = Arc::new(HcBackend::new());
    let hub = Hub::new(backend, mains_path, Arc::clone(&log_daemon));
    let stop = Arc::new(AtomicBool::new(false));
    let hub_handle = hub.start(Arc::clone(&stop));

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
        hub,
    });

    let (err_tx, err_rx) = mpsc::channel::<String>();

    let mcp_handle = {
        let stop_mcp = Arc::clone(&stop);
        let log_mcp = Arc::clone(&log_raw);
        thread::spawn(move || mcp_server.serve(stop_mcp, log_mcp))
    };

    #[cfg(unix)]
    let ipc_handle = {
        let stop_ipc = Arc::clone(&stop);
        let st_ipc = Arc::clone(&state);
        let tx_ipc = err_tx.clone();
        thread::spawn(move || {
            if let Err(e) = serve_ipc(unix_ln, stop_ipc, st_ipc) {
                let _ = tx_ipc.send(format!("ipc socket server: {e}"));
            }
        })
    };

    log_daemon(&format!(
        "started pid={pid} version={version} sock={} relay={} mcp={mcp_url}",
        sock_path.display(),
        relay_dir.display()
    ));

    let mut run_err: Option<String> = None;
    loop {
        if sig::triggered() {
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
    mcp_unblock.unblock();

    #[cfg(unix)]
    {
        // Wake up blocking accept() on the Unix socket so the IPC thread exits cleanly.
        let _ = std::os::unix::net::UnixStream::connect(&sock_path);
        let _ = ipc_handle.join();
    }
    let _ = fs::remove_file(&sock_path);
    let _ = mcp_handle.join();
    let _ = hub_handle.join();

    log_daemon(&format!("stopped pid={pid}"));
    drop(lock_file);

    match run_err {
        Some(e) => Err(e),
        None => Ok(()),
    }
}

#[cfg(unix)]
fn serve_ipc(
    ln: std::os::unix::net::UnixListener,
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
                thread::spawn(move || handle_ipc_conn(stream, st));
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

#[cfg(unix)]
fn handle_ipc_conn(mut stream: std::os::unix::net::UnixStream, state: Arc<IpcState>) {
    let _ = stream.set_read_timeout(Some(Duration::from_secs(10)));
    let read_stream = match stream.try_clone() {
        Ok(s) => s,
        Err(_) => return,
    };
    let req = match ipc::read_message::<_, Request>(read_stream) {
        Ok(r) => r,
        Err(e) if e == "EOF" => return,
        Err(e) => {
            let _ = ipc::write_message(&mut stream, &Response::err("bad_request", e));
            return;
        }
    };
    let _ = stream.set_read_timeout(None);

    let resp = dispatch_ipc(req, &state);
    let _ = stream.set_write_timeout(Some(Duration::from_secs(10)));
    let _ = ipc::write_message(&mut stream, &resp);
}

fn dispatch_ipc(req: Request, state: &IpcState) -> Response {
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
            Err(HubError::Internal(m)) => Response::err("backend_error", m),
        },
        OP_PROFILES => match state.hub.profiles() {
            Ok(res) => Response::ok(&res),
            Err(e) => map_hub_error(e),
        },
        OP_ME => {
            let args: MeArgs = match req.args {
                Some(v) => match json::from_str::<MeArgs>(&json::to_string(&v)) {
                    Ok(a) => a,
                    Err(e) => return Response::err("bad_request", e.to_string()),
                },
                None => MeArgs::default(),
            };
            match state.hub.me(&req.from, args) {
                Ok(rec) => Response::ok(&rec),
                Err(e) => map_hub_error(e),
            }
        }
        OP_PEERS => {
            let args: PeersArgs = match req.args {
                Some(v) => match json::from_str::<PeersArgs>(&json::to_string(&v)) {
                    Ok(a) => a,
                    Err(e) => return Response::err("bad_request", e.to_string()),
                },
                None => PeersArgs::default(),
            };
            let query = args.query.unwrap_or_default();
            match state.hub.peers(&req.from, &query) {
                Ok(res) => Response::ok(&res),
                Err(e) => map_hub_error(e),
            }
        }
        other => Response::err("unknown_op", format!("unknown operation {other:?}")),
    }
}

fn map_hub_error(err: HubError) -> Response {
    match err {
        HubError::Refused(m) => Response::err("refused", m),
        HubError::Internal(m) => Response::err("internal_error", m),
    }
}
