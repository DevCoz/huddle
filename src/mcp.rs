use crate::backend::{
    herdr_scope, obj_i64, obj_str, obj_str_vec, parse_herdr_addr, SCOPE_HERDR_APP,
};
use crate::caller;
use crate::command_layer::{McpAgent, McpGetResultOut, McpSession, StartMainOptions};
use crate::hub::{Hub, HubError};
use crate::ipc::FromInfo;
use crate::util::{base64url_no_pad, constant_time_eq, now_rfc3339, random_bytes};
use miniserde::json::{self, Object, Value};
use std::fs::{self, OpenOptions};
use std::io::{ErrorKind, Read, Write};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;
use crate::http::{Header, Request, Response, Server};

pub const SERVER_INSTRUCTIONS: &str = "huddle's command layer for desktop apps: see and direct the coding agents the user runs in herdr-app and herdr on this machine. herdr-app is one session and each herdr session is another; agents work with the agents in their own session, and this entry sees every session.";

pub const HERDR_REFUSAL_MESSAGE: &str = "huddle's MCP entry is the command layer for desktop apps; you are running inside a herdr or herdr-app terminal, so use the huddle command there.";

const PROTOCOL_VERSION: &str = "2025-06-18";
const MAX_BODY_BYTES: u64 = 1 << 20;

const TOOLS_JSON: &str = concat!(
    r#"[{"name":"list_agents","title":"List Agents","description":"List the sessions agents run in (herdr-app, and each herdr session as herdr:<name>, with whether it is running) and every live main agent and subagent in them, grouped by session: id, session, tier, parent, CLI, project, status, charter, doing, turn and terminal address. Agents work with the agents in their own session; this list covers every session.","inputSchema":{"type":"object","properties":{},"additionalProperties":false},"annotations":{"title":"List Agents","readOnlyHint":true,"idempotentHint":true,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"peek_agent","title":"Peek Agent","description":"Read the bottom lines of an agent's terminal screen along with its current status and whether it is blocked at a dialog.","inputSchema":{"type":"object","properties":{"agent":{"type":"string","description":"The agent id (or terminal address) to inspect."},"lines":{"type":"integer","description":"Number of bottom lines to return (default 30)."}},"required":["agent"],"additionalProperties":false},"annotations":{"title":"Peek Agent","readOnlyHint":true,"idempotentHint":true,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"send_message","title":"Send Message","description":"Queue a message to a main agent or subagent and follow the turn it starts; returns an operation id to check with get_result.","inputSchema":{"type":"object","properties":{"agent":{"type":"string","description":"The target agent id (main agent or subagent)."},"text":{"type":"string","description":"The message text to send to the agent."}},"required":["agent","text"],"additionalProperties":false},"annotations":{"title":"Send Message","readOnlyHint":false,"idempotentHint":false,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"ask_agent","title":"Ask Agent","description":"Queue a question to an agent that it answers with huddle reply; returns a question id to check with get_result.","inputSchema":{"type":"object","properties":{"agent":{"type":"string","description":"The target agent id to ask."},"question":{"type":"string","description":"The question text for the agent to answer with huddle reply."}},"required":["agent","question"],"additionalProperties":false},"annotations":{"title":"Ask Agent","readOnlyHint":false,"idempotentHint":false,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"start_agent","title":"Start Agent","description":"Start a new main agent in a folder using a CLI kind (claude, codex, kimi, grok, agy) or a named profile from agents.json, in the session you choose (herdr-app or a herdr session from list_agents), shown there as a tab; returns an operation id and the agent's id.","inputSchema":{"type":"object","properties":{"cli":{"type":"string","description":"CLI kind to launch (claude, codex, kimi, grok, or agy), using main.<cli> from agents.json."},"profile":{"type":"string","description":"Named profile from agents.json (such as claude, codex, or agy-boost) whose arguments are used."},"session":{"type":"string","description":"The session to start it in, as list_agents names it: herdr-app, or herdr:<name> for a herdr session. Default: herdr-app when installed, else herdr's default session."},"folder":{"type":"string","description":"Working directory where the main agent starts."},"prompt":{"type":"string","description":"Optional first prompt sent once the agent reaches its prompt."},"name":{"type":"string","description":"Optional preferred huddle id for the new main agent."}},"required":["folder"],"additionalProperties":false},"annotations":{"title":"Start Agent","readOnlyHint":false,"idempotentHint":false,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"interrupt_agent","title":"Interrupt Agent","description":"Interrupt an agent's currently running turn while keeping its session open.","inputSchema":{"type":"object","properties":{"agent":{"type":"string","description":"The agent id whose current turn should be interrupted."}},"required":["agent"],"additionalProperties":false},"annotations":{"title":"Interrupt Agent","readOnlyHint":false,"idempotentHint":true,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"answer_dialog","title":"Answer Dialog","description":"Press keys and optionally type text to answer a dialog on a blocked agent, returning its updated screen.","inputSchema":{"type":"object","properties":{"agent":{"type":"string","description":"The blocked agent id showing a dialog."},"keys":{"type":"array","items":{"type":"string"},"description":"Key names to press in order (for example enter, down, up, 1, 2, y, n, esc)."},"text":{"type":"string","description":"Optional text to type before pressing keys."}},"required":["agent","keys"],"additionalProperties":false},"annotations":{"title":"Answer Dialog","readOnlyHint":false,"idempotentHint":false,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"rename_agent","title":"Rename Agent","description":"Give a main agent a new name. Its queued messages and open questions follow it, and an agent that later starts in the same project with the same CLI gets the name back. Refused while the agent has subagents.","inputSchema":{"type":"object","properties":{"agent":{"type":"string","description":"The main agent id to rename."},"name":{"type":"string","description":"The new name: letters, digits and dashes."}},"required":["agent","name"],"additionalProperties":false},"annotations":{"title":"Rename Agent","readOnlyHint":false,"idempotentHint":true,"destructiveHint":false,"openWorldHint":false}},"#,
    r#"{"name":"close_agent","title":"Close Agent","description":"End and remove an agent terminal along with any subagents it owns.","inputSchema":{"type":"object","properties":{"agent":{"type":"string","description":"The agent id to end and remove."}},"required":["agent"],"additionalProperties":false},"annotations":{"title":"Close Agent","readOnlyHint":false,"idempotentHint":false,"destructiveHint":true,"openWorldHint":false}},"#,
    r#"{"name":"get_result","title":"Get Result","description":"Check the status and result of an id returned by send_message, ask_agent, or start_agent.","inputSchema":{"type":"object","properties":{"id":{"type":"string","description":"The id returned by send_message, ask_agent, or start_agent."}},"required":["id"],"additionalProperties":false},"annotations":{"title":"Get Result","readOnlyHint":true,"idempotentHint":true,"destructiveHint":false,"openWorldHint":false}}]"#
);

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

    pub fn serve(
        self,
        hub: Arc<Hub>,
        stop: Arc<AtomicBool>,
        log_raw: Arc<dyn Fn(&str) + Send + Sync>,
    ) {
        let token = Arc::new(self.token);
        let version = Arc::new(self.version);
        let port = self.port;

        while !stop.load(Ordering::Relaxed) {
            match self.server.recv_timeout(Duration::from_millis(250)) {
                Ok(Some(req)) => {
                    let hub_c = Arc::clone(&hub);
                    let tok = Arc::clone(&token);
                    let ver = Arc::clone(&version);
                    let log = Arc::clone(&log_raw);
                    crate::util::spawn_thread(Box::new(move || {
                        handle_request(req, port, &tok, &ver, &hub_c, &log)
                    }));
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
    hub: &Arc<Hub>,
    log_raw: &Arc<dyn Fn(&str) + Send + Sync>,
) {
    let http_method = req.method().as_str().to_string();
    let url = req.url().to_string();
    let host = header_val(&req, "Host").unwrap_or("").to_string();
    let origin = header_val(&req, "Origin").unwrap_or("").to_string();
    let auth = header_val(&req, "Authorization").map(str::to_string);
    let ua = header_val(&req, "User-Agent").unwrap_or("").to_string();
    let peer_addr = req.remote_addr().copied();

    let mut mcp_method = "-".to_string();
    let mut rpc_id_json = "null".to_string();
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
            if let Some(idv) = obj.get("id") {
                rpc_id_json = json::to_string(idv);
            }
        }
    }

    let log_access = |status: u16, m: &str, caller_lbl: &str| {
        let lbl = if caller_lbl.is_empty() {
            "unknown"
        } else {
            caller_lbl
        };
        log_raw(&format!(
            "{} mcp method={} mcp_method={} status={} caller={} ua={}",
            now_rfc3339(),
            http_method,
            m,
            status,
            json::to_string(&lbl),
            json::to_string(&ua)
        ));
    };

    // 1. Host check (DNS rebinding protection).
    if !check_host(&host, port) {
        log_access(403, &mcp_method, "unknown");
        respond_text(req, 403, "Forbidden: invalid Host header\n", None);
        return;
    }

    // 2. Origin check.
    if !check_origin(&origin) {
        log_access(403, &mcp_method, "unknown");
        respond_text(req, 403, "Forbidden: invalid Origin header\n", None);
        return;
    }

    // 3. Route & token authentication.
    let (authed, matched_route) = check_token(&url, auth.as_deref(), token);
    if !matched_route {
        log_access(404, &mcp_method, "unknown");
        respond_text(req, 404, "404 page not found\n", None);
        return;
    }
    if !authed {
        log_access(401, &mcp_method, "unknown");
        respond_text(
            req,
            401,
            "Unauthorized\n",
            Some(("WWW-Authenticate", "Bearer")),
        );
        return;
    }

    // 4. Caller process ancestry check.
    let caller_info = caller::lookup(peer_addr, port);
    let caller_label = if caller_info.unknown || caller_info.label.trim().is_empty() {
        "unknown"
    } else {
        caller_info.label.as_str()
    };
    if caller_info.blocked {
        log_access(403, &mcp_method, caller_label);
        let payload = format!(
            r#"{{"jsonrpc":"2.0","id":{rpc_id_json},"error":{{"code":-32000,"message":{}}}}}"#,
            json::to_string(&HERDR_REFUSAL_MESSAGE)
        );
        respond_json(req, 403, &payload);
        return;
    }

    if http_method != "POST" {
        log_access(405, &mcp_method, caller_label);
        respond_text(
            req,
            405,
            "Method Not Allowed\n",
            Some(("Allow", "POST")),
        );
        return;
    }

    if !body_ok || body.len() as u64 > MAX_BODY_BYTES {
        log_access(400, &mcp_method, caller_label);
        respond_json(
            req,
            400,
            r#"{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"request body unreadable or too large"}}"#,
        );
        return;
    }

    let Ok(Value::Object(msg)) = json::from_str::<Value>(&body) else {
        log_access(400, &mcp_method, caller_label);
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
        log_access(
            202,
            if method.is_empty() { "-" } else { &method },
            caller_label,
        );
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
        "tools/call" => handle_tool_call(&id_json, msg.get("params"), hub, caller_label),
        _ => (
            200,
            format!(
                r#"{{"jsonrpc":"2.0","id":{id_json},"error":{{"code":-32601,"message":"method not found"}}}}"#
            ),
        ),
    };

    log_access(
        status,
        if method.is_empty() { "-" } else { &method },
        caller_label,
    );
    respond_json(req, status, &payload);
}

fn handle_tool_call(
    id_json: &str,
    params: Option<&Value>,
    hub: &Arc<Hub>,
    caller_label: &str,
) -> (u16, String) {
    let Some(Value::Object(p)) = params else {
        return jsonrpc_error(id_json, -32602, "missing params object");
    };
    let tool_name = obj_str(p, "name").unwrap_or_default();
    let empty_obj = Object::new();
    let args = match p.get("arguments") {
        Some(Value::Object(o)) => o,
        Some(Value::Null) | None => &empty_obj,
        _ => return jsonrpc_error(id_json, -32602, "arguments must be a JSON object"),
    };

    let outcome: Result<(String, Value), HubError> = match tool_name.as_str() {
        "list_agents" => hub.list_all_agents().map(|list| {
            let text = format_mcp_agents_text(&list.sessions, &list.agents);
            (text, list.to_json_value())
        }),
        "peek_agent" => {
            let agent = obj_str(args, "agent").unwrap_or_default();
            let lines = obj_i64(args, "lines").unwrap_or(0);
            hub.peek_agent(&agent, lines).map(|res| {
                let text = format!(
                    "{} ({}, {}, {}) status={} blocked={} turn={}\n\n{}",
                    res.agent,
                    res.address,
                    res.cli,
                    res.tier,
                    res.status,
                    res.blocked,
                    res.turn,
                    res.screen
                );
                (text, res.to_json_value())
            })
        }
        "send_message" => {
            let agent = obj_str(args, "agent").unwrap_or_default();
            let text_arg = obj_str(args, "text").unwrap_or_default();
            hub.send_mcp_message(&agent, caller_label, &text_arg)
                .map(|res| {
                    let text = format!(
                        "Queued message {} for {} ({}). Check progress with get_result.",
                        res.id, res.agent, res.address
                    );
                    (text, res.to_json_value())
                })
        }
        "ask_agent" => {
            let agent = obj_str(args, "agent").unwrap_or_default();
            let question = obj_str(args, "question").unwrap_or_default();
            hub.ask_mcp(&agent, caller_label, &question).map(|res| {
                let text = format!(
                    "Queued question {} for {} ({}). Check for the reply with get_result.",
                    res.id, res.agent, res.address
                );
                (text, res.to_json_value())
            })
        }
        "start_agent" => {
            let opts = StartMainOptions {
                cli: obj_str(args, "cli").unwrap_or_default(),
                profile: obj_str(args, "profile").unwrap_or_default(),
                backend: String::new(),
                session: obj_str(args, "session").unwrap_or_default(),
                dir: obj_str(args, "folder").unwrap_or_default(),
                prompt: obj_str(args, "prompt").unwrap_or_default(),
                name: obj_str(args, "name").unwrap_or_default(),
                from_mcp: true,
                caller_label: caller_label.to_string(),
            };
            hub.start_main(&FromInfo::default(), opts).map(|res| {
                let text = format!(
                    "Started main agent {} ({}, in {}) with id {}. Check status with get_result.",
                    res.agent,
                    res.address,
                    session_of_address(&res.address),
                    res.id
                );
                let mut o = Object::new();
                o.insert("id".into(), Value::String(res.id));
                o.insert("agent".into(), Value::String(res.agent));
                o.insert("address".into(), Value::String(res.address));
                (text, Value::Object(o))
            })
        }
        "interrupt_agent" => {
            let agent = obj_str(args, "agent").unwrap_or_default();
            hub.interrupt_agent(&agent).map(|res| {
                let text = format!("Interrupted {} ({}).", res.agent, res.address);
                (text, res.to_json_value())
            })
        }
        "answer_dialog" => {
            let agent = obj_str(args, "agent").unwrap_or_default();
            let keys = obj_str_vec(args, "keys");
            let text_arg = obj_str(args, "text").unwrap_or_default();
            hub.answer_dialog(&agent, keys, &text_arg).map(|res| {
                let text = format!(
                    "{} ({}) status={} blocked={}\n\n{}",
                    res.agent, res.address, res.status, res.blocked, res.screen
                );
                (text, res.to_json_value())
            })
        }
        "rename_agent" => {
            let agent = obj_str(args, "agent").unwrap_or_default();
            let name = obj_str(args, "name").unwrap_or_default();
            hub.rename_agent(&agent, &name).map(|rec| {
                let text = format!("{agent} is now {}.", rec.id);
                (text, rec.to_json_value())
            })
        }
        "close_agent" => {
            let agent = obj_str(args, "agent").unwrap_or_default();
            hub.close_agent(&agent).map(|res| {
                let text = format!("Closed {} ({}).", res.agent, res.address);
                (text, res.to_json_value())
            })
        }
        "get_result" => {
            let id = obj_str(args, "id").unwrap_or_default();
            hub.get_result(&id).map(|res| {
                let text = format_get_result_text(&res);
                (text, res.to_json_value())
            })
        }
        other => {
            return jsonrpc_error(id_json, -32602, &format!("unknown tool {other:?}"));
        }
    };

    match outcome {
        Ok((text, structured)) => (
            200,
            format!(
                r#"{{"jsonrpc":"2.0","id":{id_json},"result":{{"content":[{{"type":"text","text":{}}}],"structuredContent":{}}}}}"#,
                json::to_string(&text),
                json::to_string(&structured)
            ),
        ),
        Err(err) => {
            let msg = match err {
                HubError::Refused(m) | HubError::Internal(m) => m,
                HubError::Cancelled => "cancelled".to_string(),
            };
            (
                200,
                format!(
                    r#"{{"jsonrpc":"2.0","id":{id_json},"result":{{"content":[{{"type":"text","text":{}}}],"isError":true}}}}"#,
                    json::to_string(&msg)
                ),
            )
        }
    }
}

fn jsonrpc_error(id_json: &str, code: i64, msg: &str) -> (u16, String) {
    (
        200,
        format!(
            r#"{{"jsonrpc":"2.0","id":{id_json},"error":{{"code":{code},"message":{}}}}}"#,
            json::to_string(&msg)
        ),
    )
}

fn session_of_address(addr: &str) -> String {
    if let Some((sess, _)) = parse_herdr_addr(addr) {
        herdr_scope(sess)
    } else {
        SCOPE_HERDR_APP.to_string()
    }
}

fn format_mcp_agents_text(sessions: &[McpSession], agents: &[McpAgent]) -> String {
    use std::fmt::Write as _;
    let mut b = String::new();
    if sessions.is_empty() {
        b.push_str("No herdr-app or herdr session found.");
    } else {
        b.push_str("Sessions:");
        for sess in sessions {
            let mut notes: Vec<String> = Vec::new();
            if sess.default {
                notes.push("herdr's default session".to_string());
            }
            if !sess.running {
                notes.push("not running".to_string());
            } else if sess.agents == 1 {
                notes.push("1 agent".to_string());
            } else {
                notes.push(format!("{} agents", sess.agents));
            }
            let _ = write!(b, "\n- {} ({})", sess.name, notes.join(", "));
        }
    }
    if agents.is_empty() {
        b.push_str("\n\nNo live agents.");
        return b;
    }
    let mut current = "\0";
    for a in agents {
        if a.session.as_str() != current {
            current = a.session.as_str();
            b.push_str("\n\n");
            b.push_str(&a.session);
            b.push(':');
        }
        let _ = write!(
            b,
            "\n{} [{}, {}, {}] addr={} turn={} project={}",
            a.id, a.tier, a.cli, a.status, a.address, a.turn, a.project
        );
        if !a.parent.is_empty() {
            b.push_str(" parent=");
            b.push_str(&a.parent);
        }
        if !a.charter.is_empty() {
            b.push_str(" charter=");
            b.push_str(&json::to_string(&a.charter));
        }
        if !a.doing.is_empty() {
            b.push_str(" doing=");
            b.push_str(&json::to_string(&a.doing));
        }
    }
    b
}

fn format_get_result_text(r: &McpGetResultOut) -> String {
    let mut b = format!("{} ({}) agent={} status={}", r.id, r.kind, r.agent, r.status);
    for (prefix, val) in [
        (" agent_state=", r.agent_state.as_str()),
        (" took=", if r.kind == "question" { "" } else { r.took.as_str() }),
        ("\n", r.note.as_str()),
        ("\n\n", r.reply.as_str()),
        ("\n\n", r.result.as_str()),
        ("\n\n", r.screen.as_str()),
    ] {
        if !val.is_empty() {
            b.push_str(prefix);
            b.push_str(val);
        }
    }
    b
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

/// Runs `huddle mcp`: stdio-to-HTTP JSON-RPC bridge for desktop MCP clients.
pub fn run_stdio_bridge() -> Result<(), String> {
    use std::io::BufRead;

    crate::util::install_stop_signal();
    crate::client::ensure_daemon().map_err(|e| e.to_string())?;

    let token_path = crate::paths::token_path()?;
    let token = load_or_create_token(&token_path)?;
    let port = crate::paths::mcp_port()?;
    let auth = format!("Bearer {token}");
    let ua = format!("huddle-mcp/{}", crate::version::version());

    let stdin = std::io::stdin();
    let mut reader = stdin.lock();
    let stdout = std::io::stdout();
    let mut out = stdout.lock();
    let mut session_id = String::new();
    let mut line = String::new();

    loop {
        if crate::util::stop_signaled() {
            return Ok(());
        }
        line.clear();
        let n = reader
            .read_line(&mut line)
            .map_err(|e| format!("read stdin: {e}"))?;
        let payload = line.trim();
        if !payload.is_empty() {
            let mut hdrs: Vec<(&str, &str)> = vec![
                ("Content-Type", "application/json"),
                ("Accept", "application/json, text/event-stream"),
                ("Authorization", &auth),
                ("User-Agent", &ua),
            ];
            if !session_id.is_empty() {
                hdrs.push(("Mcp-Session-Id", &session_id));
            }
            let (status, sid, body) = crate::http::post_local(
                port,
                "/mcp",
                &hdrs,
                payload.as_bytes(),
                Duration::from_secs(60),
            )?;
            if let Some(s) = sid {
                session_id = s;
            }
            if status != 202 {
                let text = String::from_utf8_lossy(&body);
                let trimmed = text.trim();
                if !trimmed.is_empty() {
                    if let Ok(val) = json::from_str::<Value>(trimmed) {
                        let compact = json::to_string(&val);
                        out.write_all(compact.as_bytes())
                            .and_then(|_| out.write_all(b"\n"))
                            .and_then(|_| out.flush())
                            .map_err(|e| format!("write stdout: {e}"))?;
                    } else {
                        let flat = trimmed
                            .replace("\r\n", " ")
                            .replace(['\n', '\t'], " ");
                        eprintln!("huddle mcp: HTTP {status}: {}", flat.trim());
                    }
                }
            }
        }
        if n == 0 {
            return Ok(());
        }
    }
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
    fn tools_schema_is_valid_json_with_10_tools() {
        let parsed = json::from_str::<Value>(TOOLS_JSON).expect("TOOLS_JSON must parse");
        let Value::Array(arr) = parsed else {
            panic!("expected array");
        };
        assert_eq!(arr.len(), 10);
    }
}
