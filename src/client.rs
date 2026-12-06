use crate::ipc::{self, FromInfo, Request, Response};
use crate::paths;
use miniserde::json::{self, Value};
use miniserde::{Deserialize, Serialize};
use std::env;
use std::fmt;
use std::fs::OpenOptions;
use std::io::{self, ErrorKind};
use std::path::Path;
use std::process::{Command, Stdio};
use std::thread;
use std::time::{Duration, Instant};

const START_TIMEOUT: Duration = Duration::from_secs(5);
const POLL_INTERVAL: Duration = Duration::from_millis(50);
const IO_TIMEOUT: Duration = Duration::from_secs(20);

#[derive(Debug)]
pub enum CallError {
    Refused(String),
    Other(String),
}

impl fmt::Display for CallError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            CallError::Refused(m) | CallError::Other(m) => f.write_str(m),
        }
    }
}

pub fn call<A: Serialize, R: Deserialize>(op: &str, args: Option<&A>) -> Result<R, CallError> {
    call_as(FromInfo::current(), op, args)
}

pub fn call_as<A: Serialize, R: Deserialize>(
    from: FromInfo,
    op: &str,
    args: Option<&A>,
) -> Result<R, CallError> {
    let args_val = match args {
        Some(a) => {
            let encoded = json::to_string(a);
            Some(
                json::from_str::<Value>(&encoded)
                    .map_err(|e| CallError::Other(format!("encode {op:?} args: {e}")))?,
            )
        }
        None => None,
    };

    let result_val = call_raw(from, op, args_val)?;
    let encoded = match result_val {
        Some(v) => json::to_string(&v),
        None => "null".to_string(),
    };
    json::from_str::<R>(&encoded)
        .map_err(|e| CallError::Other(format!("decode {op:?} response: {e}")))
}

fn call_raw(from: FromInfo, op: &str, args: Option<Value>) -> Result<Option<Value>, CallError> {
    let sock_path = paths::socket_path().map_err(CallError::Other)?;
    let req = Request {
        op: op.to_string(),
        args,
        from,
        via: None,
    };

    let resp = match send_once(&sock_path, &req) {
        SendOutcome::Response(r) => r,
        SendOutcome::CallErr(e) => return Err(CallError::Other(e)),
        SendOutcome::DialErr(err) => {
            if is_permission_error(&err) {
                return Err(relay_stub_error());
            }
            match start_daemon() {
                Ok(()) => wait_and_send(&sock_path, &req)?,
                Err(start_err) => {
                    if is_permission_error(&start_err) {
                        return Err(relay_stub_error());
                    }
                    return Err(CallError::Other(format!("start daemon: {start_err}")));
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
    CallErr(String),
}

#[cfg(unix)]
fn send_once(sock_path: &Path, req: &Request) -> SendOutcome {
    use std::os::unix::net::UnixStream;

    let mut stream = match UnixStream::connect(sock_path) {
        Ok(s) => s,
        Err(e) => return SendOutcome::DialErr(e),
    };
    let _ = stream.set_read_timeout(Some(IO_TIMEOUT));
    let _ = stream.set_write_timeout(Some(IO_TIMEOUT));

    if let Err(e) = ipc::write_message(&mut stream, req) {
        return SendOutcome::CallErr(format!("write request: {e}"));
    }
    match ipc::read_message::<_, Response>(stream) {
        Ok(resp) => SendOutcome::Response(resp),
        Err(e) => SendOutcome::CallErr(format!("read response: {e}")),
    }
}

#[cfg(not(unix))]
fn send_once(_sock_path: &Path, _req: &Request) -> SendOutcome {
    SendOutcome::CallErr("unix socket IPC is not supported on this platform yet".into())
}

fn wait_and_send(sock_path: &Path, req: &Request) -> Result<Response, CallError> {
    let deadline = Instant::now() + START_TIMEOUT;
    loop {
        match send_once(sock_path, req) {
            SendOutcome::Response(r) => return Ok(r),
            SendOutcome::CallErr(e) => return Err(CallError::Other(e)),
            SendOutcome::DialErr(err) => {
                if is_permission_error(&err) {
                    return Err(relay_stub_error());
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

fn relay_stub_error() -> CallError {
    let dir = paths::relay_dir()
        .map(|p| p.display().to_string())
        .unwrap_or_else(|_| "<relay dir>".to_string());
    CallError::Other(format!(
        "this sandbox cannot reach the daemon socket and the file relay ({dir}) is not yet implemented in milestone R1"
    ))
}

fn start_daemon() -> io::Result<()> {
    paths::ensure_runtime_dir().map_err(io::Error::other)?;
    let log_path = paths::log_path().map_err(io::Error::other)?;

    let mut opts = OpenOptions::new();
    opts.create(true).append(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    let log_out = opts.open(&log_path)?;
    let log_err = log_out.try_clone()?;

    let exe = env::current_exe()?;
    let mut cmd = Command::new(exe);
    cmd.arg("daemon")
        .stdin(Stdio::null())
        .stdout(Stdio::from(log_out))
        .stderr(Stdio::from(log_err));

    #[cfg(unix)]
    {
        use std::os::unix::process::CommandExt;
        cmd.process_group(0);
    }

    let _child = cmd.spawn()?;
    Ok(())
}
