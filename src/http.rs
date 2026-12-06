// Minimal HTTP/1.1 server on std::net + httparse (tiny_http-compatible subset).
use std::io::{Cursor, Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError};
use std::sync::{Arc, Mutex};
use std::thread::JoinHandle;
use std::time::Duration;

const MAX_HEADER_BYTES: usize = 64 * 1024;
const MAX_BODY_BYTES: usize = 4 << 20;

pub struct AStr(String);
impl AStr {
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

pub struct HeaderField(AStr);
impl HeaderField {
    pub fn as_str(&self) -> &AStr {
        &self.0
    }
}

pub struct Header {
    pub field: HeaderField,
    pub value: AStr,
}

impl Header {
    pub fn from_bytes(k: &[u8], v: &[u8]) -> Result<Header, ()> {
        let k = std::str::from_utf8(k).map_err(|_| ())?;
        let v = std::str::from_utf8(v).map_err(|_| ())?;
        if k.contains(['\r', '\n', ':']) || v.contains(['\r', '\n']) {
            return Err(());
        }
        Ok(Header {
            field: HeaderField(AStr(k.into())),
            value: AStr(v.into()),
        })
    }
}

pub struct Method(String);
impl Method {
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

pub struct Response {
    code: u16,
    headers: Vec<Header>,
    body: String,
}

impl Response {
    pub fn from_string<S: Into<String>>(s: S) -> Response {
        Response {
            code: 200,
            headers: Vec::new(),
            body: s.into(),
        }
    }
    pub fn with_status_code(mut self, c: u16) -> Response {
        self.code = c;
        self
    }
    pub fn with_header(mut self, h: Header) -> Response {
        self.headers.push(h);
        self
    }
}

pub struct Request {
    stream: TcpStream,
    peer_addr: Option<SocketAddr>,
    method: Method,
    url: String,
    headers: Vec<Header>,
    body: Cursor<Vec<u8>>,
}

impl Request {
    pub fn headers(&self) -> &[Header] {
        &self.headers
    }
    pub fn method(&self) -> &Method {
        &self.method
    }
    pub fn url(&self) -> &str {
        &self.url
    }
    pub fn remote_addr(&self) -> Option<&SocketAddr> {
        self.peer_addr.as_ref()
    }
    pub fn as_reader(&mut self) -> &mut dyn Read {
        &mut self.body
    }
    pub fn respond(mut self, r: Response) -> std::io::Result<()> {
        let reason = match r.code {
            200 => "OK",
            202 => "Accepted",
            400 => "Bad Request",
            401 => "Unauthorized",
            403 => "Forbidden",
            404 => "Not Found",
            405 => "Method Not Allowed",
            413 => "Payload Too Large",
            _ => "Error",
        };
        let mut head = format!(
            "HTTP/1.1 {} {}\r\nContent-Length: {}\r\nConnection: close\r\n",
            r.code,
            reason,
            r.body.len()
        );
        for h in &r.headers {
            head.push_str(h.field.0.as_str());
            head.push_str(": ");
            head.push_str(h.value.as_str());
            head.push_str("\r\n");
        }
        head.push_str("\r\n");
        self.stream.write_all(head.as_bytes())?;
        self.stream.write_all(r.body.as_bytes())
    }
}

pub struct Server {
    rx: Mutex<Receiver<Request>>,
    stop: Arc<AtomicBool>,
    local_addr: SocketAddr,
    accept_handle: Mutex<Option<JoinHandle<()>>>,
}

impl Server {
    pub fn http(addr: (&str, u16)) -> std::io::Result<Server> {
        let ln = TcpListener::bind(addr)?;
        let local_addr = ln.local_addr()?;
        let stop = Arc::new(AtomicBool::new(false));
        let stop_c = Arc::clone(&stop);
        let (tx, rx) = mpsc::channel();
        let handle = crate::util::spawn_thread(Box::new(move || {
            for conn in ln.incoming() {
                if stop_c.load(Ordering::Relaxed) {
                    break;
                }
                if let Ok(s) = conn {
                    let tx = tx.clone();
                    crate::util::spawn_thread(Box::new(move || {
                        if let Some(r) = read_request(s) {
                            let _ = tx.send(r);
                        }
                    }));
                }
            }
        }));
        Ok(Server {
            rx: Mutex::new(rx),
            stop,
            local_addr,
            accept_handle: Mutex::new(Some(handle)),
        })
    }

    #[cfg(test)]
    pub fn local_port(&self) -> u16 {
        self.local_addr.port()
    }

    pub fn recv_timeout(&self, d: Duration) -> std::io::Result<Option<Request>> {
        match self.rx.lock().unwrap().recv_timeout(d) {
            Ok(r) => Ok(Some(r)),
            Err(RecvTimeoutError::Timeout) => Ok(None),
            Err(RecvTimeoutError::Disconnected) => Err(std::io::Error::other("closed")),
        }
    }

    pub fn unblock(&self) {
        self.stop.store(true, Ordering::SeqCst);
        if TcpStream::connect_timeout(&self.local_addr, Duration::from_millis(200)).is_ok() {
            if let Some(h) = self.accept_handle.lock().unwrap().take() {
                let _ = h.join();
            }
        }
    }
}

fn is_chunked(headers: &[Header]) -> bool {
    headers.iter().any(|h| {
        h.field.0.as_str().eq_ignore_ascii_case("transfer-encoding")
            && h.value
                .as_str()
                .split(',')
                .any(|tok| tok.trim().eq_ignore_ascii_case("chunked"))
    })
}

fn read_request(mut s: TcpStream) -> Option<Request> {
    let peer_addr = s.peer_addr().ok();
    let _ = s.set_read_timeout(Some(Duration::from_secs(30)));
    let mut buf = Vec::with_capacity(4096);
    let mut chunk = [0u8; 4096];
    loop {
        let n = s.read(&mut chunk).ok()?;
        if n == 0 {
            return None;
        }
        buf.extend_from_slice(&chunk[..n]);
        let mut hs = [httparse::EMPTY_HEADER; 64];
        let mut req = httparse::Request::new(&mut hs);
        match req.parse(&buf) {
            Ok(httparse::Status::Complete(off)) => {
                let headers: Vec<Header> = req
                    .headers
                    .iter()
                    .filter_map(|h| Header::from_bytes(h.name.as_bytes(), h.value).ok())
                    .collect();
                let (method, url) = (Method(req.method?.to_string()), req.path?.to_string());
                let body = if is_chunked(&headers) {
                    read_chunked_body(&mut s, &buf[off..], MAX_BODY_BYTES)?
                } else {
                    let len: usize = headers
                        .iter()
                        .find(|h| h.field.0.as_str().eq_ignore_ascii_case("content-length"))
                        .and_then(|h| h.value.as_str().trim().parse().ok())
                        .unwrap_or(0)
                        .min(MAX_BODY_BYTES);
                    let mut body = buf[off..].to_vec();
                    while body.len() < len {
                        let n = s.read(&mut chunk).ok()?;
                        if n == 0 {
                            break;
                        }
                        body.extend_from_slice(&chunk[..n]);
                    }
                    body.truncate(len);
                    body
                };
                return Some(Request {
                    stream: s,
                    peer_addr,
                    method,
                    url,
                    headers,
                    body: Cursor::new(body),
                });
            }
            Ok(httparse::Status::Partial) if buf.len() < MAX_HEADER_BYTES => continue,
            _ => return None,
        }
    }
}

fn read_chunked_body<R: Read>(
    reader: &mut R,
    initial: &[u8],
    max_bytes: usize,
) -> Option<Vec<u8>> {
    let mut raw = initial.to_vec();
    let mut pos: usize = 0;
    let mut out = Vec::new();
    let mut tmp = [0u8; 4096];

    loop {
        // Parse next chunk-size line using httparse::parse_chunk_size.
        let (hdr_len, chunk_size) = loop {
            match httparse::parse_chunk_size(&raw[pos..]) {
                Ok(httparse::Status::Complete((n, sz))) => break (n, sz),
                Ok(httparse::Status::Partial) => {
                    if raw.len() - pos > 1024 {
                        return None;
                    }
                    let n = reader.read(&mut tmp).ok()?;
                    if n == 0 {
                        return None;
                    }
                    raw.extend_from_slice(&tmp[..n]);
                }
                Err(_) => return None,
            }
        };
        pos += hdr_len;

        if chunk_size == 0 {
            // Consume optional trailer headers + terminating CRLF (up to 16 KiB).
            let trailer_start = pos;
            loop {
                if raw[pos..].starts_with(b"\r\n") {
                    return Some(out);
                }
                if raw[pos..].windows(4).any(|w| w == b"\r\n\r\n") {
                    return Some(out);
                }
                if raw.len() - trailer_start > 16 * 1024 {
                    return None;
                }
                let n = reader.read(&mut tmp).ok()?;
                if n == 0 {
                    // EOF cleanly ends a 0-length final chunk even if caller closed early.
                    return Some(out);
                }
                raw.extend_from_slice(&tmp[..n]);
            }
        }

        let sz = usize::try_from(chunk_size).ok()?;
        if sz > max_bytes.saturating_sub(out.len()) {
            return None;
        }
        let need = sz.checked_add(2)?; // chunk data + trailing \r\n
        while raw.len() - pos < need {
            let n = reader.read(&mut tmp).ok()?;
            if n == 0 {
                return None;
            }
            raw.extend_from_slice(&tmp[..n]);
        }
        out.extend_from_slice(&raw[pos..pos + sz]);
        if &raw[pos + sz..pos + need] != b"\r\n" {
            return None;
        }
        pos += need;

        // Compact already-consumed buffer so memory stays bounded.
        if pos > 8192 {
            raw.drain(..pos);
            pos = 0;
        }
    }
}

/// Minimal HTTP/1.1 POST client to `127.0.0.1:<port><path>`, returning
/// `(status_code, mcp_session_id, body)`.
pub fn post_local(
    port: u16,
    path: &str,
    headers: &[(&str, &str)],
    body: &[u8],
    timeout: Duration,
) -> Result<(u16, Option<String>, Vec<u8>), String> {
    let mut s = TcpStream::connect(("127.0.0.1", port))
        .map_err(|e| format!("post mcp message: {e}"))?;
    let _ = s.set_read_timeout(Some(timeout));
    let _ = s.set_write_timeout(Some(timeout));

    let mut req = format!(
        "POST {path} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nContent-Length: {}\r\nConnection: close\r\n",
        body.len()
    );
    for &(k, v) in headers {
        req.push_str(k);
        req.push_str(": ");
        req.push_str(v);
        req.push_str("\r\n");
    }
    req.push_str("\r\n");
    s.write_all(req.as_bytes())
        .and_then(|_| s.write_all(body))
        .map_err(|e| format!("post mcp message: {e}"))?;

    let mut buf = Vec::with_capacity(4096);
    let mut chunk = [0u8; 4096];
    loop {
        let n = s
            .read(&mut chunk)
            .map_err(|e| format!("read mcp response: {e}"))?;
        if n == 0 {
            return Err("read mcp response: unexpected EOF".into());
        }
        buf.extend_from_slice(&chunk[..n]);
        let mut hs = [httparse::EMPTY_HEADER; 64];
        let mut resp = httparse::Response::new(&mut hs);
        match resp.parse(&buf) {
            Ok(httparse::Status::Complete(off)) => {
                let code = resp.code.unwrap_or(0);
                let mut sid = None;
                let mut content_len: Option<usize> = None;
                let mut chunked = false;
                for h in resp.headers.iter() {
                    let val = std::str::from_utf8(h.value).unwrap_or("").trim();
                    if h.name.eq_ignore_ascii_case("mcp-session-id") && !val.is_empty() {
                        sid = Some(val.to_string());
                    } else if h.name.eq_ignore_ascii_case("content-length") {
                        content_len = val.parse().ok();
                    } else if h.name.eq_ignore_ascii_case("transfer-encoding")
                        && val
                            .split(',')
                            .any(|t| t.trim().eq_ignore_ascii_case("chunked"))
                    {
                        chunked = true;
                    }
                }
                let out_body = if chunked {
                    read_chunked_body(&mut s, &buf[off..], MAX_BODY_BYTES)
                        .ok_or_else(|| "read mcp response: invalid chunked body".to_string())?
                } else {
                    let limit = content_len.unwrap_or(MAX_BODY_BYTES).min(MAX_BODY_BYTES);
                    let mut out = buf[off..].to_vec();
                    while out.len() < limit {
                        let n = s
                            .read(&mut chunk)
                            .map_err(|e| format!("read mcp response: {e}"))?;
                        if n == 0 {
                            break;
                        }
                        out.extend_from_slice(&chunk[..n]);
                    }
                    out.truncate(limit);
                    out
                };
                return Ok((code, sid, out_body));
            }
            Ok(httparse::Status::Partial) if buf.len() < MAX_HEADER_BYTES => continue,
            _ => return Err("read mcp response: malformed HTTP response".into()),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn chunked_body_decoding_and_cap() {
        let mut cursor = Cursor::new(
            b"5;ext=1\r\nhello\r\n6\r\n world\r\n0\r\nX-Trailer: ok\r\n\r\n".to_vec(),
        );
        let got = read_chunked_body(&mut cursor, b"", MAX_BODY_BYTES).unwrap();
        assert_eq!(got, b"hello world");

        // Split across initial slice and reader stream.
        let mut rest = Cursor::new(b"llo\r\n0\r\n\r\n".to_vec());
        let got2 = read_chunked_body(&mut rest, b"5\r\nhe", MAX_BODY_BYTES).unwrap();
        assert_eq!(got2, b"hello");

        // Enforces max_bytes cap.
        let mut over = Cursor::new(b"A\r\n0123456789\r\n0\r\n\r\n".to_vec());
        assert!(read_chunked_body(&mut over, b"", 8).is_none());
    }

    #[test]
    fn server_handles_chunked_post_and_unblocks_cleanly() {
        let srv = match Server::http(("127.0.0.1", 0)) {
            Ok(s) => Arc::new(s),
            Err(e) if e.kind() == std::io::ErrorKind::PermissionDenied => return,
            Err(e) => panic!("bind failed: {e}"),
        };
        let port = srv.local_port();

        let client = std::thread::spawn(move || -> std::io::Result<String> {
            let mut s = TcpStream::connect(("127.0.0.1", port))?;
            let req = format!(
                "POST /mcp HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nTransfer-Encoding: chunked\r\n\r\n\
                 6\r\n{{\"a\":1\r\n1\r\n}}\r\n0\r\n\r\n"
            );
            s.write_all(req.as_bytes())?;
            let mut resp = String::new();
            s.read_to_string(&mut resp)?;
            Ok(resp)
        });

        let mut req = match srv.recv_timeout(Duration::from_secs(2)).unwrap() {
            Some(r) => r,
            None => {
                if let Err(e) = client.join().unwrap() {
                    if e.kind() == std::io::ErrorKind::PermissionDenied {
                        return;
                    }
                    panic!("client failed: {e}");
                }
                panic!("expected request");
            }
        };
        assert!(req.remote_addr().is_some());
        let mut body = String::new();
        req.as_reader().read_to_string(&mut body).unwrap();
        assert_eq!(body, r#"{"a":1}"#);
        req.respond(Response::from_string("ok")).unwrap();

        let resp = client.join().unwrap().unwrap();
        assert!(resp.starts_with("HTTP/1.1 200 OK\r\n"), "got: {resp}");
        assert!(resp.ends_with("\r\n\r\nok"), "got: {resp}");

        // unblock() stops the accept loop and closes the channel.
        srv.unblock();
        assert!(srv.recv_timeout(Duration::from_millis(200)).is_err());
    }
}
