use crate::util::{base64url_no_pad, constant_time_eq, now_rfc3339, random_bytes};
use miniserde::json::{self, Value};
use std::fs::{self, OpenOptions};
use std::io::{ErrorKind, Read, Write};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::Duration;
use tiny_http::{Header, Request, Response, Server};

pub const SERVER_INSTRUCTIONS: &str = "huddle's command layer for desktop apps: see and direct the coding agents the user runs in herdr-app and herdr on this machine. herdr-app is one session and each herdr session is another; agents work with the agents in their own session, and this entry sees every session.";

const PROTOCOL_VERSION: &str = "2025-06-18";
const MAX_BODY_BYTES: u64 = 1 << 20;

const TOOLS_JSON: &str = r#"[
  {
    "name": "list_agents",
    "title": "List Agents",
    "description": "List the sessions agents run in (herdr-app, and each herdr session as herdr:<name>, with whether it is running) and every live main agent and subagent in them, grouped by session: id, session, tier, parent, CLI, project, status, charter, doing, turn and terminal address. Agents work with the agents in their own session; this list covers every session.",
    "inputSchema": {
      "type": "object",
      "properties": {},
      "additionalProperties": false
    },
    "annotations": {
      "title": "List Agents",
      "readOnlyHint": true,
      "idempotentHint": true,
      "destructiveHint": false,
      "openWorldHint": false
    }
  },
  {
    "name": "peek_agent",
    "title": "Peek Agent",
    "description": "Read the bottom lines of an agent's terminal screen along with its current status and whether it is blocked at a dialog.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "agent": {
          "type": "string",
          "description": "The agent id (or terminal address) to inspect."
        },
        "lines": {
          "type": "integer",
          "description": "Number of bottom lines to return (default 30)."
        }
      },
      "required": ["agent"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Peek Agent",
      "readOnlyHint": true,
      "idempotentHint": true,
      "destructiveHint": false,
      "openWorldHint": false
    }
  },
  {
    "name": "send_message",
    "title": "Send Message",
    "description": "Queue a message to a main agent or subagent and follow the turn it starts; returns an operation id to check with get_result.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "agent": {
          "type": "string",
          "description": "The target agent id (main agent or subagent)."
        },
        "text": {
          "type": "string",
          "description": "The message text to send to the agent."
        }
      },
      "required": ["agent", "text"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Send Message",
      "readOnlyHint": false,
      "idempotentHint": false,
      "destructiveHint": false,
      "openWorldHint": false
    }
  },
  {
    "name": "ask_agent",
    "title": "Ask Agent",
    "description": "Queue a question to an agent that it answers with huddle reply; returns a question id to check with get_result.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "agent": {
          "type": "string",
          "description": "The target agent id to ask."
        },
        "question": {
          "type": "string",
          "description": "The question text for the agent to answer with huddle reply."
        }
      },
      "required": ["agent", "question"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Ask Agent",
      "readOnlyHint": false,
      "idempotentHint": false,
      "destructiveHint": false,
      "openWorldHint": false
    }
  },
  {
    "name": "start_agent",
    "title": "Start Agent",
    "description": "Start a new main agent in a folder using a CLI kind (claude, codex, kimi, grok, agy) or a named profile from agents.toml, in the session you choose (herdr-app or a herdr session from list_agents), shown there as a tab; returns an operation id and the agent's id.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "cli": {
          "type": "string",
          "description": "CLI kind to launch (claude, codex, kimi, grok, or agy), using [main.<cli>] from agents.toml."
        },
        "profile": {
          "type": "string",
          "description": "Named profile from agents.toml (such as claude, codex, or agy-boost) whose arguments are used."
        },
        "session": {
          "type": "string",
          "description": "The session to start it in, as list_agents names it: herdr-app, or herdr:<name> for a herdr session. Default: herdr-app when installed, else herdr's default session."
        },
        "folder": {
          "type": "string",
          "description": "Working directory where the main agent starts."
        },
        "prompt": {
          "type": "string",
          "description": "Optional first prompt sent once the agent reaches its prompt."
        },
        "name": {
          "type": "string",
          "description": "Optional preferred huddle id for the new main agent."
        }
      },
      "required": ["folder"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Start Agent",
      "readOnlyHint": false,
      "idempotentHint": false,
      "destructiveHint": false,
      "openWorldHint": false
    }
  },
  {
    "name": "interrupt_agent",
    "title": "Interrupt Agent",
    "description": "Interrupt an agent's currently running turn while keeping its session open.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "agent": {
          "type": "string",
          "description": "The agent id whose current turn should be interrupted."
        }
      },
      "required": ["agent"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Interrupt Agent",
      "readOnlyHint": false,
      "idempotentHint": true,
      "destructiveHint": false,
      "openWorldHint": false
    }
  },
  {
    "name": "answer_dialog",
    "title": "Answer Dialog",
    "description": "Press keys and optionally type text to answer a dialog on a blocked agent, returning its updated screen.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "agent": {
          "type": "string",
          "description": "The blocked agent id showing a dialog."
        },
        "keys": {
          "type": "array",
          "items": { "type": "string" },
          "description": "Key names to press in order (for example enter, down, up, 1, 2, y, n, esc)."
        },
        "text": {
          "type": "string",
          "description": "Optional text to type before pressing keys."
        }
      },
      "required": ["agent", "keys"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Answer Dialog",
      "readOnlyHint": false,
      "idempotentHint": false,
      "destructiveHint": false,
      "openWorldHint": false
    }
  },
  {
    "name": "close_agent",
    "title": "Close Agent",
    "description": "End and remove an agent terminal along with any subagents it owns.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "agent": {
          "type": "string",
          "description": "The agent id to end and remove."
        }
      },
      "required": ["agent"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Close Agent",
      "readOnlyHint": false,
      "idempotentHint": false,
      "destructiveHint": true,
      "openWorldHint": false
    }
  },
  {
    "name": "get_result",
    "title": "Get Result",
    "description": "Check the status and result of an id returned by send_message, ask_agent, or start_agent.",
    "inputSchema": {
      "type": "object",
      "properties": {
        "id": {
          "type": "string",
          "description": "The id returned by send_message, ask_agent, or start_agent."
        }
      },
      "required": ["id"],
      "additionalProperties": false
    },
    "annotations": {
      "title": "Get Result",
      "readOnlyHint": true,
      "idempotentHint": true,
      "destructiveHint": false,
      "openWorldHint": false
    }
  }
]"#;

/// Reads the MCP auth token from `token_path`, or generates a new 43-character
/// URL-safe random token and writes it with mode 0600 on first run.
pub fn load_or_create_token(token_path: &Path) -> Result<String, String> {
    match read_token(token_path) {
        Ok(tok) => return Ok(tok),
        Err(ReadTokenErr::NotFound) => {}
        Err(ReadTokenErr::Other(e)) => return Err(e),
    }

    if let Some(dir) = token_path.parent() {
        fs::create_dir_all(dir)
            .map_err(|e| format!("create config dir for token: {e}"))?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = fs::set_permissions(dir, fs::Permissions::from_mode(0o700));
        }
    }

    let mut raw = [0u8; 32];
    random_bytes(&mut raw)?;
    let tok = base64url_no_pad(&raw);

    let mut opts = OpenOptions::new();
    opts.create_new(true).write(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }

    match opts.open(token_path) {
        Ok(mut f) => {
            if let Err(e) = f.write_all(format!("{tok}\n").as_bytes()) {
                drop(f);
                let _ = fs::remove_file(token_path);
                return Err(format!("write token file: {e}"));
            }
            drop(f);
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt;
                let _ = fs::set_permissions(token_path, fs::Permissions::from_mode(0o600));
            }
            Ok(tok)
        }
        Err(e) if e.kind() == ErrorKind::AlreadyExists => match read_token(token_path) {
            Ok(existing) => Ok(existing),
            Err(ReadTokenErr::NotFound) => Err(format!(
                "token file {} disappeared",
                token_path.display()
            )),
            Err(ReadTokenErr::Other(err)) => Err(err),
        },
        Err(e) => Err(format!("create token file: {e}")),
    }
}

enum ReadTokenErr {
    NotFound,
    Other(String),
}

fn read_token(token_path: &Path) -> Result<String, ReadTokenErr> {
    match fs::read_to_string(token_path) {
        Ok(raw) => {
            let tok = raw.trim().to_string();
            if tok.is_empty() {
                Err(ReadTokenErr::Other(format!(
                    "token file {} is empty",
                    token_path.display()
                )))
            } else {
                Ok(tok)
            }
        }
        Err(e) if e.kind() == ErrorKind::NotFound => Err(ReadTokenErr::NotFound),
        Err(e) => Err(ReadTokenErr::Other(format!(
            "read token file {}: {e}",
            token_path.display()
        ))),
    }
}

/// Validates that `Host` is exactly `127.0.0.1:<port>` or `localhost:<port>`.
pub fn check_host(host: &str, port: u16) -> bool {
    let h = host.trim().to_ascii_lowercase();
    h == format!("127.0.0.1:{port}") || h == format!("localhost:{port}")
}

/// Allows absent Origin, `"null"`, non-http(s) schemes, and http(s) origins
/// whose host is `localhost` or `127.0.0.1` without userinfo.
pub fn check_origin(origin: &str) -> bool {
    let o = origin.trim();
    if o.is_empty() || o.eq_ignore_ascii_case("null") {
        return true;
    }
    let Some((scheme, rest)) = o.split_once(':') else {
        return false;
    };
    if !is_valid_scheme(scheme) {
        return false;
    }
    let scheme_lc = scheme.to_ascii_lowercase();
    if scheme_lc != "http" && scheme_lc != "https" {
        return true;
    }
    let Some(after_slashes) = rest.strip_prefix("//") else {
        return false;
    };
    let authority = after_slashes
        .split(['/', '?', '#'])
        .next()
        .unwrap_or("");
    if authority.is_empty() || authority.contains('@') {
        return false;
    }
    let host = match authority.rsplit_once(':') {
        Some((h, port_str)) if !h.contains('[') => {
            if port_str.is_empty() || !port_str.bytes().all(|b| b.is_ascii_digit()) {
                return false;
            }
            h
        }
        _ => authority,
    };
    let host_lc = host.to_ascii_lowercase();
    host_lc == "localhost" || host_lc == "127.0.0.1"
}

fn is_valid_scheme(s: &str) -> bool {
    let mut bytes = s.bytes();
    let Some(first) = bytes.next() else {
        return false;
    };
    if !first.is_ascii_alphabetic() {
        return false;
    }
    bytes.all(|b| b.is_ascii_alphanumeric() || b == b'+' || b == b'-' || b == b'.')
}

/// Checks whether `url` targets `/mcp` (with Bearer header) or `/mcp/<token>`.
/// Returns `(authenticated, matched_route)`.
pub fn check_token(url: &str, auth_header: Option<&str>, expected: &str) -> (bool, bool) {
    let path = url.split_once('?').map(|(p, _)| p).unwrap_or(url);
    if expected.is_empty() {
        return (false, path == "/mcp" || path.starts_with("/mcp/"));
    }
    if path == "/mcp" {
        if let Some(auth) = auth_header {
            let trimmed = auth.trim();
            if trimmed.len() > 7 && trimmed[..7].eq_ignore_ascii_case("Bearer ") {
                let cand = trimmed[7..].trim();
                return (constant_time_eq(cand, expected), true);
            }
        }
        return (false, true);
    }
    if let Some(rest) = path.strip_prefix("/mcp/") {
        if rest.is_empty() || rest.contains('/') {
            return (false, false);
        }
        return (constant_time_eq(rest, expected), true);
    }
    (false, false)
}

pub struct McpServer {
    server: Arc<Server>,
    port: u16,
    token: String,
    version: String,
}

impl McpServer {
    pub fn bind(port: u16, token: String, version: String) -> Result<Self, String> {
        let server = Server::http(("127.0.0.1", port))
            .map_err(|e| format!("listen on 127.0.0.1:{port}: {e}"))?;
        Ok(Self {
            server: Arc::new(server),
            port,
            token,
            version,
        })
    }

    pub fn unblock_handle(&self) -> Arc<Server> {
        Arc::clone(&self.server)
    }

    pub fn serve(self, stop: Arc<AtomicBool>, log_raw: Arc<dyn Fn(&str) + Send + Sync>) {
        let token = Arc::new(self.token);
        let version = Arc::new(self.version);
        let port = self.port;

        while !stop.load(Ordering::Relaxed) {
            match self.server.recv_timeout(Duration::from_millis(250)) {
                Ok(Some(req)) => {
                    let tok = Arc::clone(&token);
                    let ver = Arc::clone(&version);
                    let log = Arc::clone(&log_raw);
                    thread::spawn(move || handle_request(req, port, &tok, &ver, &log));
                }
                Ok(None) => {}
                Err(_) => break,
            }
        }
    }
}

fn header_val<'a>(req: &'a Request, name: &str) -> Option<&'a str> {
    req.headers()
        .iter()
        .find(|h| h.field.as_str().as_str().eq_ignore_ascii_case(name))
        .map(|h| h.value.as_str())
}

fn handle_request(
    mut req: Request,
    port: u16,
    token: &str,
    version: &str,
    log_raw: &Arc<dyn Fn(&str) + Send + Sync>,
) {
    let http_method = req.method().as_str().to_string();
    let url = req.url().to_string();
    let host = header_val(&req, "Host").unwrap_or("").to_string();
    let origin = header_val(&req, "Origin").unwrap_or("").to_string();
    let auth = header_val(&req, "Authorization").map(str::to_string);
    let ua = header_val(&req, "User-Agent").unwrap_or("").to_string();

    let mut mcp_method = "-".to_string();
    let mut body = String::new();
    let mut body_ok = true;
    if http_method == "POST" {
        if req
            .as_reader()
            .take(MAX_BODY_BYTES + 1)
            .read_to_string(&mut body)
            .is_err()
        {
            body_ok = false;
        } else if let Ok(Value::Object(obj)) = json::from_str::<Value>(&body) {
            if let Some(Value::String(m)) = obj.get("method") {
                let m = m.trim();
                if !m.is_empty() {
                    mcp_method = m.to_string();
                }
            }
        }
    }

    let log_access = |status: u16, m: &str| {
        log_raw(&format!(
            "{} mcp method={} mcp_method={} status={} caller=\"unknown\" ua={}",
            now_rfc3339(),
            http_method,
            m,
            status,
            json::to_string(&ua)
        ));
    };

    // 1. Host check (DNS rebinding protection).
    if !check_host(&host, port) {
        log_access(403, &mcp_method);
        respond_text(req, 403, "Forbidden: invalid Host header\n", None);
        return;
    }

    // 2. Origin check.
    if !check_origin(&origin) {
        log_access(403, &mcp_method);
        respond_text(req, 403, "Forbidden: invalid Origin header\n", None);
        return;
    }

    // 3. Route & token authentication.
    let (authed, matched_route) = check_token(&url, auth.as_deref(), token);
    if !matched_route {
        log_access(404, &mcp_method);
        respond_text(req, 404, "404 page not found\n", None);
        return;
    }
    if !authed {
        log_access(401, &mcp_method);
        respond_text(
            req,
            401,
            "Unauthorized\n",
            Some(("WWW-Authenticate", "Bearer")),
        );
        return;
    }

    if http_method != "POST" {
        log_access(405, &mcp_method);
        respond_text(
            req,
            405,
            "Method Not Allowed\n",
            Some(("Allow", "POST")),
        );
        return;
    }

    if !body_ok || body.len() as u64 > MAX_BODY_BYTES {
        log_access(400, &mcp_method);
        respond_json(
            req,
            400,
            r#"{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"request body unreadable or too large"}}"#,
        );
        return;
    }

    let Ok(Value::Object(msg)) = json::from_str::<Value>(&body) else {
        log_access(400, &mcp_method);
        respond_json(
            req,
            400,
            r#"{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error"}}"#,
        );
        return;
    };

    let has_id = msg.contains_key("id");
    let id_json = msg
        .get("id")
        .map(json::to_string)
        .unwrap_or_else(|| "null".to_string());
    let method = match msg.get("method") {
        Some(Value::String(m)) => m.trim().to_string(),
        _ => String::new(),
    };

    // Notifications (no id, or notifications/*) receive HTTP 202 Accepted.
    if !has_id || method.starts_with("notifications/") {
        log_access(202, if method.is_empty() { "-" } else { &method });
        let _ = req.respond(Response::from_string("").with_status_code(202));
        return;
    }

    let (status, payload) = match method.as_str() {
        "initialize" => {
            let result = format!(
                r#"{{"protocolVersion":{},"capabilities":{{"tools":{{}}}},"serverInfo":{{"name":"huddle","version":{}}},"instructions":{}}}"#,
                json::to_string(&PROTOCOL_VERSION),
                json::to_string(&version),
                json::to_string(&SERVER_INSTRUCTIONS),
            );
            (
                200,
                format!(r#"{{"jsonrpc":"2.0","id":{id_json},"result":{result}}}"#),
            )
        }
        "ping" => (
            200,
            format!(r#"{{"jsonrpc":"2.0","id":{id_json},"result":{{}}}}"#),
        ),
        "tools/list" => (
            200,
            format!(r#"{{"jsonrpc":"2.0","id":{id_json},"result":{{"tools":{TOOLS_JSON}}}}}"#),
        ),
        "tools/call" => (
            200,
            format!(
                r#"{{"jsonrpc":"2.0","id":{id_json},"result":{{"content":[{{"type":"text","text":"not yet implemented in milestone R1"}}],"isError":true}}}}"#
            ),
        ),
        _ => (
            200,
            format!(
                r#"{{"jsonrpc":"2.0","id":{id_json},"error":{{"code":-32601,"message":"method not found"}}}}"#
            ),
        ),
    };

    log_access(status, if method.is_empty() { "-" } else { &method });
    respond_json(req, status, &payload);
}

fn respond_json(req: Request, status: u16, body: &str) {
    let ct = Header::from_bytes(&b"Content-Type"[..], &b"application/json"[..]).unwrap();
    let _ = req.respond(
        Response::from_string(body)
            .with_status_code(status)
            .with_header(ct),
    );
}

fn respond_text(req: Request, status: u16, body: &str, extra_header: Option<(&str, &str)>) {
    let ct =
        Header::from_bytes(&b"Content-Type"[..], &b"text/plain; charset=utf-8"[..]).unwrap();
    let mut resp = Response::from_string(body)
        .with_status_code(status)
        .with_header(ct);
    if let Some((k, v)) = extra_header {
        if let Ok(h) = Header::from_bytes(k.as_bytes(), v.as_bytes()) {
            resp = resp.with_header(h);
        }
    }
    let _ = req.respond(resp);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn host_and_origin_checks() {
        assert!(check_host("127.0.0.1:47615", 47615));
        assert!(check_host("LOCALHOST:47615", 47615));
        assert!(!check_host("127.0.0.1:47616", 47615));
        assert!(!check_host("evil.example:47615", 47615));
        assert!(!check_host("127.0.0.1", 47615));

        assert!(check_origin(""));
        assert!(check_origin("null"));
        assert!(check_origin("http://localhost:3000"));
        assert!(check_origin("https://127.0.0.1:8443"));
        assert!(check_origin("http://localhost"));
        assert!(check_origin("chrome-extension://abcdef"));
        assert!(!check_origin("https://evil.example"));
        assert!(!check_origin("http://localhost@evil.example"));
        assert!(!check_origin("http://127.0.0.1.evil.example"));
        assert!(!check_origin("not-a-url"));
    }

    #[test]
    fn token_auth_checks() {
        let tok = "secret-token-123";
        assert_eq!(check_token("/mcp", Some("Bearer secret-token-123"), tok), (true, true));
        assert_eq!(check_token("/mcp", Some("bearer secret-token-123"), tok), (true, true));
        assert_eq!(check_token("/mcp", Some("Bearer wrong"), tok), (false, true));
        assert_eq!(check_token("/mcp", None, tok), (false, true));
        assert_eq!(check_token("/mcp/secret-token-123", None, tok), (true, true));
        assert_eq!(check_token("/mcp/wrong", None, tok), (false, true));
        assert_eq!(check_token("/mcp/", None, tok), (false, false));
        assert_eq!(check_token("/mcp/secret-token-123/extra", None, tok), (false, false));
        assert_eq!(check_token("/other", Some("Bearer secret-token-123"), tok), (false, false));
    }

    #[test]
    fn tools_schema_is_valid_json_with_9_tools() {
        let parsed = json::from_str::<Value>(TOOLS_JSON).expect("TOOLS_JSON must parse");
        let Value::Array(arr) = parsed else {
            panic!("expected array");
        };
        assert_eq!(arr.len(), 9);
    }
}
