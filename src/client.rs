use crate::ipc::{self, FromInfo, FromValue, Request, Response, ToValue, VIA_RELAY};
use crate::paths;
use crate::util::{random_hex, stop_signaled};
use miniserde::json::{self, Value};
use std::env;
use std::fmt;
use std::fs::{self, OpenOptions};
use std::io::{self, ErrorKind, Read, Write};
use std::path::Path;
#[cfg(unix)]
use std::process::{Command, Stdio};
use std::thread;
use std::time::{Duration, Instant};

const START_TIMEOUT: Duration = Duration::from_secs(5);
const POLL_INTERVAL: Duration = Duration::from_millis(50);
const IO_TIMEOUT: Duration = Duration::from_secs(20);
const RELAY_POLL_INTERVAL: Duration = Duration::from_millis(100);
const RELAY_CLAIM_DEADLINE: Duration = Duration::from_secs(5);
const MAX_RESPONSE_BYTES: usize = 16 << 20;

pub enum CallError {
    Refused(String),
    Cancelled,
    Other(String),
}

impl fmt::Display for CallError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            CallError::Refused(m) | CallError::Other(m) => f.write_str(m),
            CallError::Cancelled => f.write_str("cancelled"),
        }
    }
}

pub fn call<A: ToValue, R: FromValue>(op: &str, args: Option<&A>) -> Result<R, CallError> {
    call_with_timeout(op, args, Some(IO_TIMEOUT), false)
}

/// Issues a potentially long-running blocking call (e.g., waiting `huddle ask`)
/// with no read timeout, aborting cleanly if `util::stop_signaled()` triggers.
pub fn call_long<A: ToValue, R: FromValue>(op: &str, args: Option<&A>) -> Result<R, CallError> {
    call_with_timeout(op, args, None, true)
}

pub fn call_with_timeout<A: ToValue, R: FromValue>(
    op: &str,
    args: Option<&A>,
    timeout: Option<Duration>,
    check_signal: bool,
) -> Result<R, CallError> {
    call_as(FromInfo::current(), op, args, timeout, check_signal)
}

pub fn call_as<A: ToValue, R: FromValue>(
    from: FromInfo,
    op: &str,
    args: Option<&A>,
    timeout: Option<Duration>,
    check_signal: bool,
) -> Result<R, CallError> {
    let args_val = args.map(ToValue::to_value);
    let val = call_raw(from, op, args_val, timeout, check_signal)?;
    R::from_value(val).map_err(|e| CallError::Other(format!("decode {op:?} response: {e}")))
}

pub fn ensure_daemon() -> Result<(), CallError> {
    let _ = call_raw(
        FromInfo::current(),
        ipc::OP_STATUS,
        None,
        Some(Duration::from_secs(15)),
        false,
    )?;
    Ok(())
}

/// Connects directly to `<runtime_dir>/huddle.sock` without auto-starting the daemon.
pub fn probe_daemon_status(runtime_dir: &Path) -> Result<crate::ipc::StatusResult, String> {
    let sock_path = runtime_dir.join("huddle.sock");
    let req = Request {
        op: ipc::OP_STATUS.to_string(),
        args: None,
        from: FromInfo::current(),
        via: None,
    };
    let resp = match send_once(&sock_path, &req, Some(Duration::from_secs(3)), false) {
        SendOutcome::Response(r) => r,
        SendOutcome::DialErr(e) => return Err(e.to_string()),
        SendOutcome::Cancelled => return Err("cancelled".into()),
        SendOutcome::CallErr(e) => return Err(e),
    };
    if !resp.ok {
        return Err(resp
            .error
            .map(|e| e.message)
            .unwrap_or_else(|| "daemon returned status error".into()));
    }
    crate::ipc::StatusResult::from_value(resp.result)
        .map_err(|e| format!("decode status response: {e}"))
}

fn call_raw(
    from: FromInfo,
    op: &str,
    args: Option<Value>,
    timeout: Option<Duration>,
    check_signal: bool,
) -> Result<Option<Value>, CallError> {
    let sock_path = paths::socket_path().map_err(CallError::Other)?;
    let req = Request {
        op: op.to_string(),
        args,
        from,
        via: None,
    };

    let resp = match send_once(&sock_path, &req, timeout, check_signal) {
        SendOutcome::Response(r) => r,
        SendOutcome::Cancelled => return Err(CallError::Cancelled),
        SendOutcome::CallErr(e) => return Err(CallError::Other(e)),
        SendOutcome::DialErr(err) => {
            if is_permission_error(&err) {
                call_relay(&req, timeout, check_signal)?
            } else {
                match start_daemon() {
                    Ok(()) => wait_and_send(&sock_path, &req, timeout, check_signal)?,
                    Err(start_err) => {
                        if is_permission_error(&start_err) {
                            call_relay(&req, timeout, check_signal)?
                        } else {
                            return Err(CallError::Other(format!("start daemon: {start_err}")));
                        }
                    }
                }
            }
        }
    };

    if !resp.ok {
        if let Some(err) = resp.error {
            if err.code == "refused" {
                return Err(CallError::Refused(err.message));
            }
            return Err(CallError::Other(err.message));
        }
        return Err(CallError::Other(format!(
            "daemon returned error for {op:?}"
        )));
    }
    Ok(resp.result)
}

enum SendOutcome {
    Response(Response),
    DialErr(io::Error),
    Cancelled,
    CallErr(String),
}

fn send_once(
    sock_path: &Path,
    req: &Request,
    timeout: Option<Duration>,
    check_signal: bool,
) -> SendOutcome {
    use crate::ipc::UnixStream;

    let mut stream = match UnixStream::connect(sock_path) {
        Ok(s) => s,
        Err(e) => return SendOutcome::DialErr(e),
    };
    let _ = stream.set_write_timeout(Some(IO_TIMEOUT));
    if let Err(e) = ipc::write_message(&mut stream, req) {
        return SendOutcome::CallErr(format!("write request: {e}"));
    }

    let deadline = timeout.map(|d| Instant::now() + d);
    let _ = stream.set_read_timeout(Some(Duration::from_millis(200)));

    let mut buf = Vec::with_capacity(256);
    let mut chunk = [0u8; 4096];
    loop {
        if check_signal && stop_signaled() {
            return SendOutcome::Cancelled;
        }
        if let Some(dl) = deadline {
            if Instant::now() >= dl {
                return SendOutcome::CallErr("read response: timed out".into());
            }
        }
        match stream.read(&mut chunk) {
            Ok(0) => break,
            Ok(n) => {
                buf.extend_from_slice(&chunk[..n]);
                if chunk[..n].contains(&b'\n') || buf.len() >= MAX_RESPONSE_BYTES {
                    break;
                }
            }
            Err(e)
                if matches!(
                    e.kind(),
                    ErrorKind::WouldBlock | ErrorKind::TimedOut | ErrorKind::Interrupted
                ) =>
            {
                continue;
            }
            Err(e) => return SendOutcome::CallErr(format!("read response: {e}")),
        }
    }

    if buf.is_empty() {
        return SendOutcome::CallErr("read response: EOF".into());
    }
    let line = String::from_utf8_lossy(&buf);
    let first = line.split('\n').next().unwrap_or("").trim_end_matches('\r');
    match json::from_str::<Value>(first)
        .map_err(|e| e.to_string())
        .and_then(|v| Response::from_value(Some(v)))
    {
        Ok(resp) => SendOutcome::Response(resp),
        Err(e) => SendOutcome::CallErr(format!("decode response: {e}")),
    }
}

#[cfg(windows)]
pub fn shutdown_daemon(sock: &Path, pid: u32) -> Result<(), String> {
    let req = Request {
        op: "_shutdown".into(),
        args: Some(Value::String(pid.to_string())),
        from: FromInfo::current(),
        via: None,
    };
    match send_once(sock, &req, Some(IO_TIMEOUT), false) {
        SendOutcome::Response(r) if r.ok => Ok(()),
        SendOutcome::DialErr(_) if !crate::util::pid_exists(pid) => Ok(()),
        SendOutcome::DialErr(e) => Err(e.to_string()),
        SendOutcome::CallErr(e) => Err(e),
        _ => Err("daemon shutdown refused".into()),
    }
}

fn wait_and_send(
    sock_path: &Path,
    req: &Request,
    timeout: Option<Duration>,
    check_signal: bool,
) -> Result<Response, CallError> {
    let deadline = Instant::now() + START_TIMEOUT;
    loop {
        if check_signal && stop_signaled() {
            return Err(CallError::Cancelled);
        }
        match send_once(sock_path, req, timeout, check_signal) {
            SendOutcome::Response(r) => return Ok(r),
            SendOutcome::Cancelled => return Err(CallError::Cancelled),
            SendOutcome::CallErr(e) => return Err(CallError::Other(e)),
            SendOutcome::DialErr(err) => {
                if is_permission_error(&err) {
                    return call_relay(req, timeout, check_signal);
                }
                if Instant::now() >= deadline {
                    return Err(CallError::Other(format!(
                        "daemon did not answer on {} within {}s: {err}",
                        sock_path.display(),
                        START_TIMEOUT.as_secs()
                    )));
                }
                thread::sleep(POLL_INTERVAL);
            }
        }
    }
}

fn call_relay(
    base_req: &Request,
    timeout: Option<Duration>,
    check_signal: bool,
) -> Result<Response, CallError> {
    let relay_dir = paths::relay_dir().map_err(CallError::Other)?;
    fs::create_dir_all(&relay_dir).map_err(|e| {
        CallError::Other(format!("open relay dir {}: {e}", relay_dir.display()))
    })?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(&relay_dir, fs::Permissions::from_mode(0o700));
    }

    let req = Request {
        op: base_req.op.clone(),
        args: base_req.args.clone(),
        from: base_req.from.clone(),
        via: Some(VIA_RELAY.to_string()),
    };
    let mut data = json::to_string(&req.to_value());
    data.push('\n');

    let id = format!("r-{}", random_hex(8));
    let tmp_path = relay_dir.join(format!(".{id}.req.tmp"));
    let req_path = relay_dir.join(format!("{id}.req.json"));
    let resp_path = relay_dir.join(format!("{id}.resp.json"));

    write_private_file(&tmp_path, data.as_bytes())
        .map_err(|e| CallError::Other(format!("write relay request: {e}")))?;
    if let Err(e) = fs::rename(&tmp_path, &req_path) {
        let _ = fs::remove_file(&tmp_path);
        return Err(CallError::Other(format!("publish relay request: {e}")));
    }

    let sent_at = Instant::now();
    let deadline = timeout.map(|d| sent_at + d);

    loop {
        if let Ok(raw) = fs::read_to_string(&resp_path) {
            let _ = fs::remove_file(&resp_path);
            let line = raw.trim();
            return json::from_str::<Value>(line)
                .map_err(|e| e.to_string())
                .and_then(|v| Response::from_value(Some(v)))
                .map_err(|e| CallError::Other(format!("decode relay response: {e}")));
        }

        if sent_at.elapsed() >= RELAY_CLAIM_DEADLINE && req_path.exists() {
            let _ = fs::remove_file(&req_path);
            return Err(CallError::Other(format!(
                "this sandbox cannot reach the daemon socket and no huddle daemon picked up the relay request in {}",
                relay_dir.display()
            )));
        }

        if check_signal && stop_signaled() {
            let _ = fs::remove_file(&req_path);
            return Err(CallError::Cancelled);
        }

        if let Some(dl) = deadline {
            if Instant::now() >= dl {
                let _ = fs::remove_file(&req_path);
                return Err(CallError::Other("relay request timed out".into()));
            }
        }

        thread::sleep(RELAY_POLL_INTERVAL);
    }
}

fn write_private_file(path: &Path, data: &[u8]) -> io::Result<()> {
    let mut opts = OpenOptions::new();
    opts.create(true).write(true).truncate(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    let mut f = opts.open(path)?;
    f.write_all(data)
}

fn is_permission_error(err: &io::Error) -> bool {
    if err.kind() == ErrorKind::PermissionDenied {
        return true;
    }
    #[cfg(unix)]
    {
        // EPERM (1) and EACCES (13) on macOS and Linux.
        if let Some(code) = err.raw_os_error() {
            if code == 1 || code == 13 {
                return true;
            }
        }
    }
    false
}

#[cfg(unix)]
fn start_daemon() -> io::Result<()> {
    paths::ensure_runtime_dir().map_err(io::Error::other)?;
    let log_path = paths::log_path().map_err(io::Error::other)?;

    use std::os::unix::fs::OpenOptionsExt;
    use std::os::unix::process::CommandExt;
    let mut opts = OpenOptions::new();
    opts.create(true).append(true).mode(0o600);
    let log_out = opts.open(&log_path)?;
    let log_err = log_out.try_clone()?;

    let exe = env::current_exe()?;
    let mut cmd = Command::new(exe);
    cmd.arg("daemon")
        .stdin(Stdio::null())
        .stdout(Stdio::from(log_out))
        .stderr(Stdio::from(log_err));

    cmd.process_group(0);

    let _child = cmd.spawn()?;
    Ok(())
}

#[cfg(windows)]
fn start_daemon() -> io::Result<()> {
    use std::os::windows::ffi::OsStrExt;
    use std::ptr::null;
    use windows_sys::Win32::Foundation::CloseHandle;
    use windows_sys::Win32::System::Threading::{
        CreateProcessW, CREATE_NO_WINDOW, PROCESS_INFORMATION, STARTUPINFOW,
    };

    paths::ensure_runtime_dir().map_err(io::Error::other)?;
    let exe: Vec<u16> = env::current_exe()?.as_os_str().encode_wide().chain(Some(0)).collect();
    let mut args: Vec<u16> = "huddle daemon".encode_utf16().chain(Some(0)).collect();
    let startup = STARTUPINFOW {
        cb: std::mem::size_of::<STARTUPINFOW>() as u32,
        ..Default::default()
    };
    let mut process = PROCESS_INFORMATION::default();
    // The daemon writes its own log. Inheriting handles here keeps capture pipes
    // open in callers such as the launcher, installer, and MCP clients.
    let created = unsafe {
        CreateProcessW(
            exe.as_ptr(), args.as_mut_ptr(), null(), null(), 0, CREATE_NO_WINDOW,
            null(), null(), &startup, &mut process,
        )
    };
    if created == 0 {
        return Err(io::Error::last_os_error());
    }
    unsafe {
        CloseHandle(process.hThread);
        CloseHandle(process.hProcess);
    }
    Ok(())
}
