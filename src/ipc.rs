use miniserde::json::{self, Array, Number, Object, Value};
use std::collections::BTreeMap;
use std::env;
use std::io::{BufRead, BufReader, Read, Write};

#[cfg(unix)]
pub use std::os::unix::net::{UnixListener, UnixStream};
#[cfg(windows)]
pub use uds_windows::{UnixListener, UnixStream};

pub const OP_STATUS: &str = "status";
pub const OP_AGENTS: &str = "agents";
pub const OP_ME: &str = "me";
pub const OP_RENAME: &str = "rename";
pub const OP_PEERS: &str = "peers";
pub const OP_TELL: &str = "tell";
pub const OP_ASK: &str = "ask";
pub const OP_REPLY: &str = "reply";
pub const OP_PROFILES: &str = "profiles";
pub const OP_SPAWN: &str = "spawn";
pub const OP_SEND: &str = "send";
pub const OP_WAIT: &str = "wait";
pub const OP_RESULT: &str = "result";
pub const OP_STEER: &str = "steer";
pub const OP_STOP: &str = "stop";
pub const OP_CLOSE: &str = "close";
pub const OP_LS: &str = "ls";
pub const OP_PEEK: &str = "peek";
pub const OP_ANSWER: &str = "answer";
pub const OP_START_MAIN: &str = "start_main";
pub const OP_HERDR_EVENT: &str = "herdr_event";

pub const VIA_CLI: &str = "cli";
pub const VIA_RELAY: &str = "relay";

const ALLOWED_FROM_ENV: &[&str] = &[
    "HC_TERMINAL_ID",
    "HERDR_PANE_ID",
    "HERDR_SOCKET_PATH",
    "HUDDLE_ID",
    "HUDDLE_HERDR_SESSION",
];

const MAX_MESSAGE_BYTES: u64 = 16 << 20;

// --- Shared compact JSON Object helpers (no miniserde derive bloat) ---

#[inline(never)]
pub fn put_str(o: &mut Object, k: &str, v: &str) {
    o.insert(k.to_string(), Value::String(v.to_string()));
}

#[inline(never)]
pub fn put_nonempty(o: &mut Object, k: &str, v: &str) {
    if !v.is_empty() {
        put_str(o, k, v);
    }
}

#[inline(never)]
pub fn put_opt_str(o: &mut Object, k: &str, v: &Option<String>) {
    if let Some(s) = v {
        put_str(o, k, s);
    }
}

#[inline(never)]
pub fn put_i64(o: &mut Object, k: &str, v: i64) {
    o.insert(k.to_string(), Value::Number(Number::I64(v)));
}

#[inline(never)]
pub fn put_opt_i64(o: &mut Object, k: &str, v: Option<i64>) {
    if let Some(n) = v {
        put_i64(o, k, n);
    }
}

#[inline(never)]
pub fn put_f64(o: &mut Object, k: &str, v: f64) {
    o.insert(k.to_string(), Value::Number(Number::F64(v)));
}

#[inline(never)]
pub fn put_opt_f64(o: &mut Object, k: &str, v: Option<f64>) {
    if let Some(n) = v {
        put_f64(o, k, n);
    }
}

#[inline(never)]
pub fn put_bool(o: &mut Object, k: &str, v: bool) {
    o.insert(k.to_string(), Value::Bool(v));
}

#[inline(never)]
pub fn put_opt_bool(o: &mut Object, k: &str, v: Option<bool>) {
    if let Some(b) = v {
        put_bool(o, k, b);
    }
}

#[inline(never)]
pub fn put_str_vec(o: &mut Object, k: &str, v: &[String]) {
    let mut arr = Array::new();
    for s in v {
        arr.push(Value::String(s.clone()));
    }
    o.insert(k.to_string(), Value::Array(arr));
}

#[inline(never)]
pub fn put_opt_str_vec(o: &mut Object, k: &str, v: &Option<Vec<String>>) {
    if let Some(vec) = v {
        put_str_vec(o, k, vec);
    }
}

#[inline(never)]
pub fn get_opt_str(o: &Object, k: &str) -> Option<String> {
    match o.get(k) {
        Some(Value::String(s)) => Some(s.clone()),
        _ => None,
    }
}

#[inline(never)]
pub fn get_str(o: &Object, k: &str) -> String {
    get_opt_str(o, k).unwrap_or_default()
}

#[inline(never)]
pub fn get_opt_i64(o: &Object, k: &str) -> Option<i64> {
    match o.get(k) {
        Some(Value::Number(Number::I64(n))) => Some(*n),
        Some(Value::Number(Number::U64(n))) => Some(*n as i64),
        Some(Value::Number(Number::F64(n))) => Some(*n as i64),
        _ => None,
    }
}

#[inline(never)]
pub fn get_i64(o: &Object, k: &str) -> i64 {
    get_opt_i64(o, k).unwrap_or(0)
}

#[inline(never)]
pub fn get_opt_f64(o: &Object, k: &str) -> Option<f64> {
    match o.get(k) {
        Some(Value::Number(Number::F64(n))) => Some(*n),
        Some(Value::Number(Number::I64(n))) => Some(*n as f64),
        Some(Value::Number(Number::U64(n))) => Some(*n as f64),
        _ => None,
    }
}

#[inline(never)]
pub fn get_f64(o: &Object, k: &str) -> f64 {
    get_opt_f64(o, k).unwrap_or(0.0)
}

#[inline(never)]
pub fn get_opt_bool(o: &Object, k: &str) -> Option<bool> {
    match o.get(k) {
        Some(Value::Bool(b)) => Some(*b),
        _ => None,
    }
}

#[inline(never)]
pub fn get_bool(o: &Object, k: &str) -> bool {
    get_opt_bool(o, k).unwrap_or(false)
}

#[inline(never)]
pub fn get_opt_str_vec(o: &Object, k: &str) -> Option<Vec<String>> {
    match o.get(k) {
        Some(Value::Array(arr)) => Some(
            arr.iter()
                .filter_map(|v| match v {
                    Value::String(s) => Some(s.clone()),
                    _ => None,
                })
                .collect(),
        ),
        _ => None,
    }
}

#[inline(never)]
pub fn get_str_vec(o: &Object, k: &str) -> Vec<String> {
    get_opt_str_vec(o, k).unwrap_or_default()
}

pub trait ToValue {
    fn to_value(&self) -> Value;
}

pub trait FromValue: Sized {
    fn from_obj(o: &Object) -> Self;

    fn from_value(v: Option<Value>) -> Result<Self, String> {
        match v {
            None | Some(Value::Null) => Ok(Self::from_obj(&Object::new())),
            Some(Value::Object(o)) => Ok(Self::from_obj(&o)),
            _ => Err("expected JSON object".into()),
        }
    }
}

impl ToValue for () {
    fn to_value(&self) -> Value {
        Value::Null
    }
}

// --- Core IPC envelope types ---

#[derive(Clone, Default)]
pub struct FromInfo {
    pub pid: u32,
    pub cwd: Option<String>,
    pub env: Option<BTreeMap<String, String>>,
}

impl FromInfo {
    pub fn current() -> Self {
        let cwd = env::current_dir()
            .ok()
            .map(|p| p.to_string_lossy().into_owned())
            .filter(|s| !s.is_empty());
        let mut map = BTreeMap::new();
        for &key in ALLOWED_FROM_ENV {
            if let Ok(val) = env::var(key) {
                if !val.is_empty() {
                    map.insert(key.to_string(), val);
                }
            }
        }
        Self {
            pid: std::process::id(),
            cwd,
            env: if map.is_empty() { None } else { Some(map) },
        }
    }

    pub fn env_val(&self, key: &str) -> &str {
        self.env
            .as_ref()
            .and_then(|m| m.get(key))
            .map(String::as_str)
            .unwrap_or("")
    }
}

impl ToValue for FromInfo {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_i64(&mut o, "pid", self.pid as i64);
        put_opt_str(&mut o, "cwd", &self.cwd);
        if let Some(ref env_map) = self.env {
            let mut eo = Object::new();
            for (k, v) in env_map {
                put_str(&mut eo, k, v);
            }
            o.insert("env".into(), Value::Object(eo));
        }
        Value::Object(o)
    }
}

impl FromValue for FromInfo {
    fn from_obj(o: &Object) -> Self {
        let env = match o.get("env") {
            Some(Value::Object(eo)) => {
                let mut m = BTreeMap::new();
                for (k, v) in eo.iter() {
                    if let Value::String(s) = v {
                        m.insert(k.clone(), s.clone());
                    }
                }
                Some(m)
            }
            _ => None,
        };
        Self {
            pid: get_i64(o, "pid").max(0) as u32,
            cwd: get_opt_str(o, "cwd"),
            env,
        }
    }
}

pub struct Request {
    pub op: String,
    pub args: Option<Value>,
    pub from: FromInfo,
    pub via: Option<String>,
}

impl ToValue for Request {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "op", &self.op);
        if let Some(ref a) = self.args {
            o.insert("args".into(), a.clone());
        }
        o.insert("from".into(), self.from.to_value());
        put_opt_str(&mut o, "via", &self.via);
        Value::Object(o)
    }
}

impl FromValue for Request {
    fn from_obj(o: &Object) -> Self {
        let from = match o.get("from") {
            Some(Value::Object(fo)) => FromInfo::from_obj(fo),
            _ => FromInfo::default(),
        };
        let args = o.get("args").and_then(|v| match v {
            Value::Null => None,
            other => Some(other.clone()),
        });
        Self {
            op: get_str(o, "op"),
            args,
            from,
            via: get_opt_str(o, "via"),
        }
    }
}

#[derive(Clone)]
pub struct IpcError {
    pub code: String,
    pub message: String,
}

pub struct Response {
    pub ok: bool,
    pub result: Option<Value>,
    pub error: Option<IpcError>,
}

impl Response {
    pub fn ok<T: ToValue>(val: &T) -> Self {
        Self {
            ok: true,
            result: Some(val.to_value()),
            error: None,
        }
    }

    pub fn err(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            ok: false,
            result: None,
            error: Some(IpcError {
                code: code.into(),
                message: message.into(),
            }),
        }
    }
}

impl ToValue for Response {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_bool(&mut o, "ok", self.ok);
        if let Some(ref r) = self.result {
            o.insert("result".into(), r.clone());
        }
        if let Some(ref e) = self.error {
            let mut eo = Object::new();
            put_str(&mut eo, "code", &e.code);
            put_str(&mut eo, "message", &e.message);
            o.insert("error".into(), Value::Object(eo));
        }
        Value::Object(o)
    }
}

impl FromValue for Response {
    fn from_obj(o: &Object) -> Self {
        let error = match o.get("error") {
            Some(Value::Object(eo)) => Some(IpcError {
                code: get_str(eo, "code"),
                message: get_str(eo, "message"),
            }),
            _ => None,
        };
        let result = o.get("result").and_then(|v| match v {
            Value::Null => None,
            other => Some(other.clone()),
        });
        Self {
            ok: get_bool(o, "ok"),
            result,
            error,
        }
    }
}

// --- Payload types ---

#[derive(Clone)]
pub struct StatusResult {
    pub pid: u32,
    pub version: String,
    pub started_at: String,
    pub uptime_seconds: i64,
    pub socket_path: String,
    pub mcp_url: String,
}

impl ToValue for StatusResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_i64(&mut o, "pid", self.pid as i64);
        put_str(&mut o, "version", &self.version);
        put_str(&mut o, "started_at", &self.started_at);
        put_i64(&mut o, "uptime_seconds", self.uptime_seconds);
        put_str(&mut o, "socket_path", &self.socket_path);
        put_str(&mut o, "mcp_url", &self.mcp_url);
        Value::Object(o)
    }
}

impl FromValue for StatusResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            pid: get_i64(o, "pid").max(0) as u32,
            version: get_str(o, "version"),
            started_at: get_str(o, "started_at"),
            uptime_seconds: get_i64(o, "uptime_seconds"),
            socket_path: get_str(o, "socket_path"),
            mcp_url: get_str(o, "mcp_url"),
        }
    }
}

#[derive(Clone, Default)]
pub struct Terminal {
    pub address: String,
    pub backend: String,
    pub session: String,
    pub name: String,
    pub program: String,
    pub folder: String,
    pub status: String,
    pub doing: String,
    pub title: String,
    pub parent: String,
    pub turn: i64,
}

impl ToValue for Terminal {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "address", &self.address);
        put_str(&mut o, "backend", &self.backend);
        put_str(&mut o, "session", &self.session);
        put_str(&mut o, "name", &self.name);
        put_str(&mut o, "program", &self.program);
        put_str(&mut o, "folder", &self.folder);
        put_str(&mut o, "status", &self.status);
        put_str(&mut o, "doing", &self.doing);
        put_str(&mut o, "title", &self.title);
        put_str(&mut o, "parent", &self.parent);
        put_i64(&mut o, "turn", self.turn);
        Value::Object(o)
    }
}

impl FromValue for Terminal {
    fn from_obj(o: &Object) -> Self {
        Self {
            address: get_str(o, "address"),
            backend: get_str(o, "backend"),
            session: get_str(o, "session"),
            name: get_str(o, "name"),
            program: get_str(o, "program"),
            folder: get_str(o, "folder"),
            status: get_str(o, "status"),
            doing: get_str(o, "doing"),
            title: get_str(o, "title"),
            parent: get_str(o, "parent"),
            turn: get_i64(o, "turn"),
        }
    }
}

#[derive(Clone)]
pub struct AgentsResult {
    pub agents: Vec<Terminal>,
}

impl ToValue for AgentsResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        let mut arr = Array::new();
        for a in &self.agents {
            arr.push(a.to_value());
        }
        o.insert("agents".into(), Value::Array(arr));
        Value::Object(o)
    }
}

impl FromValue for AgentsResult {
    fn from_obj(o: &Object) -> Self {
        let mut agents = Vec::new();
        if let Some(Value::Array(arr)) = o.get("agents") {
            for item in arr.iter() {
                if let Value::Object(ao) = item {
                    agents.push(Terminal::from_obj(ao));
                }
            }
        }
        Self { agents }
    }
}

#[derive(Clone, Default)]
pub struct ProfileDto {
    pub name: String,
    pub kind: String,
    pub args: Vec<String>,
    pub after_start: Vec<String>,
    pub r#use: String,
}

impl ToValue for ProfileDto {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        put_str(&mut o, "kind", &self.kind);
        put_str_vec(&mut o, "args", &self.args);
        put_str_vec(&mut o, "after_start", &self.after_start);
        put_str(&mut o, "use", &self.r#use);
        Value::Object(o)
    }
}

impl FromValue for ProfileDto {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
            kind: get_str(o, "kind"),
            args: get_str_vec(o, "args"),
            after_start: get_str_vec(o, "after_start"),
            r#use: get_str(o, "use"),
        }
    }
}

#[derive(Clone)]
pub struct ProfilesResult {
    pub profiles: Vec<ProfileDto>,
}

impl ToValue for ProfilesResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        let mut arr = Array::new();
        for p in &self.profiles {
            arr.push(p.to_value());
        }
        o.insert("profiles".into(), Value::Array(arr));
        Value::Object(o)
    }
}

impl FromValue for ProfilesResult {
    fn from_obj(o: &Object) -> Self {
        let mut profiles = Vec::new();
        if let Some(Value::Array(arr)) = o.get("profiles") {
            for item in arr.iter() {
                if let Value::Object(po) = item {
                    profiles.push(ProfileDto::from_obj(po));
                }
            }
        }
        Self { profiles }
    }
}

#[derive(Clone, Default)]
pub struct TurnInfo {
    pub n: i64,
    pub status: String,
    pub started: f64,
    pub ended: Option<f64>,
    pub origin: Option<String>,
    pub note: Option<String>,
    pub result: Option<String>,
    pub took: Option<String>,
}

impl TurnInfo {
    pub fn to_json_value(&self) -> Value {
        let mut o = Object::new();
        put_i64(&mut o, "n", self.n);
        put_str(&mut o, "status", &self.status);
        put_f64(&mut o, "started", self.started);
        if let Some(ended) = self.ended {
            if ended != 0.0 {
                put_f64(&mut o, "ended", ended);
            }
        }
        if let Some(ref s) = self.origin {
            put_nonempty(&mut o, "origin", s);
        }
        if let Some(ref s) = self.note {
            put_nonempty(&mut o, "note", s);
        }
        if let Some(ref s) = self.result {
            put_nonempty(&mut o, "result", s);
        }
        if let Some(ref s) = self.took {
            put_nonempty(&mut o, "took", s);
        }
        Value::Object(o)
    }
}

impl ToValue for TurnInfo {
    fn to_value(&self) -> Value {
        self.to_json_value()
    }
}

impl FromValue for TurnInfo {
    fn from_obj(o: &Object) -> Self {
        Self {
            n: get_i64(o, "n"),
            status: get_str(o, "status"),
            started: get_f64(o, "started"),
            ended: get_opt_f64(o, "ended"),
            origin: get_opt_str(o, "origin"),
            note: get_opt_str(o, "note"),
            result: get_opt_str(o, "result"),
            took: get_opt_str(o, "took"),
        }
    }
}

#[derive(Clone, Default)]
pub struct AgentRecord {
    pub id: String,
    pub backend: String,
    pub session: String,
    pub scope: String,
    pub tier: String,
    pub kind: String,
    pub profile: String,
    pub parent: String,
    pub terminal: String,
    pub project: String,
    pub cwd: String,
    pub state: String,
    pub charter: String,
    pub doing: String,
    pub description: String,
    pub turn_count: i64,
    pub turn: Option<TurnInfo>,
}

impl AgentRecord {
    pub fn to_json_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        put_nonempty(&mut o, "backend", &self.backend);
        put_nonempty(&mut o, "session", &self.session);
        put_nonempty(&mut o, "scope", &self.scope);
        put_str(&mut o, "tier", &self.tier);
        put_str(&mut o, "kind", &self.kind);
        put_nonempty(&mut o, "profile", &self.profile);
        put_nonempty(&mut o, "parent", &self.parent);
        put_str(&mut o, "terminal", &self.terminal);
        put_str(&mut o, "project", &self.project);
        put_str(&mut o, "cwd", &self.cwd);
        put_str(&mut o, "state", &self.state);
        put_str(&mut o, "charter", &self.charter);
        put_str(&mut o, "doing", &self.doing);
        put_nonempty(&mut o, "description", &self.description);
        if self.turn_count != 0 {
            put_i64(&mut o, "turn_count", self.turn_count);
        }
        if let Some(ref turn) = self.turn {
            o.insert("turn".into(), turn.to_json_value());
        }
        Value::Object(o)
    }
}

impl ToValue for AgentRecord {
    fn to_value(&self) -> Value {
        self.to_json_value()
    }
}

impl FromValue for AgentRecord {
    fn from_obj(o: &Object) -> Self {
        let turn = match o.get("turn") {
            Some(Value::Object(to)) => Some(TurnInfo::from_obj(to)),
            _ => None,
        };
        Self {
            id: get_str(o, "id"),
            backend: get_str(o, "backend"),
            session: get_str(o, "session"),
            scope: get_str(o, "scope"),
            tier: get_str(o, "tier"),
            kind: get_str(o, "kind"),
            profile: get_str(o, "profile"),
            parent: get_str(o, "parent"),
            terminal: get_str(o, "terminal"),
            project: get_str(o, "project"),
            cwd: get_str(o, "cwd"),
            state: get_str(o, "state"),
            charter: get_str(o, "charter"),
            doing: get_str(o, "doing"),
            description: get_str(o, "description"),
            turn_count: get_i64(o, "turn_count"),
            turn,
        }
    }
}

fn agents_to_array(agents: &[AgentRecord]) -> Value {
    let mut arr = Array::new();
    for a in agents {
        arr.push(a.to_value());
    }
    Value::Array(arr)
}

fn agents_from_obj(o: &Object, key: &str) -> Vec<AgentRecord> {
    let mut out = Vec::new();
    if let Some(Value::Array(arr)) = o.get(key) {
        for item in arr.iter() {
            if let Value::Object(ao) = item {
                out.push(AgentRecord::from_obj(ao));
            }
        }
    }
    out
}

#[derive(Clone, Default)]
pub struct MeArgs {
    pub charter: Option<String>,
    pub doing: Option<String>,
    pub name: Option<String>,
}
impl ToValue for MeArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_opt_str(&mut o, "charter", &self.charter);
        put_opt_str(&mut o, "doing", &self.doing);
        put_opt_str(&mut o, "name", &self.name);
        Value::Object(o)
    }
}
impl FromValue for MeArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            charter: get_opt_str(o, "charter"),
            doing: get_opt_str(o, "doing"),
            name: get_opt_str(o, "name"),
        }
    }
}

#[derive(Clone, Default)]
pub struct RenameArgs {
    pub agent: String,
    pub name: String,
}
impl ToValue for RenameArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "agent", &self.agent);
        put_str(&mut o, "name", &self.name);
        Value::Object(o)
    }
}
impl FromValue for RenameArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            agent: get_str(o, "agent"),
            name: get_str(o, "name"),
        }
    }
}

#[derive(Clone, Default)]
pub struct PeersArgs {
    pub query: Option<Vec<String>>,
}
impl ToValue for PeersArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_opt_str_vec(&mut o, "query", &self.query);
        Value::Object(o)
    }
}
impl FromValue for PeersArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            query: get_opt_str_vec(o, "query"),
        }
    }
}

#[derive(Clone, Default)]
pub struct PeersResult {
    pub you: String,
    pub scope: String,
    pub agents: Vec<AgentRecord>,
}
impl ToValue for PeersResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "you", &self.you);
        put_str(&mut o, "scope", &self.scope);
        o.insert("agents".into(), agents_to_array(&self.agents));
        Value::Object(o)
    }
}
impl FromValue for PeersResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            you: get_str(o, "you"),
            scope: get_str(o, "scope"),
            agents: agents_from_obj(o, "agents"),
        }
    }
}

#[derive(Clone, Default)]
pub struct TellArgs {
    pub to: String,
    pub text: String,
    /// Put this message in place of the sender's earlier one still waiting for `to`.
    pub replace: Option<bool>,
}
impl ToValue for TellArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "to", &self.to);
        put_str(&mut o, "text", &self.text);
        put_opt_bool(&mut o, "replace", self.replace);
        Value::Object(o)
    }
}
impl FromValue for TellArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            to: get_str(o, "to"),
            text: get_str(o, "text"),
            replace: get_opt_bool(o, "replace"),
        }
    }
}

#[derive(Clone, Default)]
pub struct TellResult {
    pub to: String,
    /// The message took the place of the sender's earlier one.
    pub replaced: bool,
}
impl ToValue for TellResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "to", &self.to);
        put_bool(&mut o, "replaced", self.replaced);
        Value::Object(o)
    }
}
impl FromValue for TellResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            to: get_str(o, "to"),
            replaced: get_bool(o, "replaced"),
        }
    }
}

#[derive(Clone, Default)]
pub struct AskArgs {
    pub to: String,
    pub text: String,
    pub no_wait: Option<bool>,
    pub timeout_seconds: Option<f64>,
    pub replace: Option<bool>,
}
impl ToValue for AskArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "to", &self.to);
        put_str(&mut o, "text", &self.text);
        put_opt_bool(&mut o, "no_wait", self.no_wait);
        put_opt_f64(&mut o, "timeout_seconds", self.timeout_seconds);
        put_opt_bool(&mut o, "replace", self.replace);
        Value::Object(o)
    }
}
impl FromValue for AskArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            to: get_str(o, "to"),
            text: get_str(o, "text"),
            no_wait: get_opt_bool(o, "no_wait"),
            timeout_seconds: get_opt_f64(o, "timeout_seconds"),
            replace: get_opt_bool(o, "replace"),
        }
    }
}

#[derive(Clone, Default)]
pub struct AskResult {
    pub id: String,
    pub to: String,
    pub reply: String,
    pub timed_out: bool,
    pub queued: bool,
    /// The question took the place of the asker's earlier message.
    pub replaced: bool,
    /// Set when a later message took this question's place before delivery: the new
    /// question's id, or "" for a plain message.
    pub replaced_by: Option<String>,
}
impl ToValue for AskResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        put_str(&mut o, "to", &self.to);
        put_str(&mut o, "reply", &self.reply);
        put_bool(&mut o, "timed_out", self.timed_out);
        put_bool(&mut o, "queued", self.queued);
        put_bool(&mut o, "replaced", self.replaced);
        put_opt_str(&mut o, "replaced_by", &self.replaced_by);
        Value::Object(o)
    }
}
impl FromValue for AskResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            id: get_str(o, "id"),
            to: get_str(o, "to"),
            reply: get_str(o, "reply"),
            timed_out: get_bool(o, "timed_out"),
            queued: get_bool(o, "queued"),
            replaced: get_bool(o, "replaced"),
            replaced_by: get_opt_str(o, "replaced_by"),
        }
    }
}

#[derive(Clone, Default)]
pub struct ReplyArgs {
    pub id: String,
    pub text: String,
}
impl ToValue for ReplyArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        put_str(&mut o, "text", &self.text);
        Value::Object(o)
    }
}
impl FromValue for ReplyArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            id: get_str(o, "id"),
            text: get_str(o, "text"),
        }
    }
}

#[derive(Clone, Default)]
pub struct ReplyResult {
    pub id: String,
    pub from: String,
}
impl ToValue for ReplyResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        put_str(&mut o, "from", &self.from);
        Value::Object(o)
    }
}
impl FromValue for ReplyResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            id: get_str(o, "id"),
            from: get_str(o, "from"),
        }
    }
}

#[derive(Clone, Default)]
pub struct SpawnArgs {
    pub profile: String,
    pub name: String,
    pub description: Option<String>,
    pub dir: Option<String>,
    pub prompt: String,
    pub no_wait: Option<bool>,
    pub timeout_seconds: Option<f64>,
}
impl ToValue for SpawnArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "profile", &self.profile);
        put_str(&mut o, "name", &self.name);
        put_opt_str(&mut o, "description", &self.description);
        put_opt_str(&mut o, "dir", &self.dir);
        put_str(&mut o, "prompt", &self.prompt);
        put_opt_bool(&mut o, "no_wait", self.no_wait);
        put_opt_f64(&mut o, "timeout_seconds", self.timeout_seconds);
        Value::Object(o)
    }
}
impl FromValue for SpawnArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            profile: get_str(o, "profile"),
            name: get_str(o, "name"),
            description: get_opt_str(o, "description"),
            dir: get_opt_str(o, "dir"),
            prompt: get_str(o, "prompt"),
            no_wait: get_opt_bool(o, "no_wait"),
            timeout_seconds: get_opt_f64(o, "timeout_seconds"),
        }
    }
}

#[derive(Clone, Default)]
pub struct SendArgs {
    pub name: String,
    pub prompt: String,
    pub no_wait: Option<bool>,
    pub timeout_seconds: Option<f64>,
}
impl ToValue for SendArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        put_str(&mut o, "prompt", &self.prompt);
        put_opt_bool(&mut o, "no_wait", self.no_wait);
        put_opt_f64(&mut o, "timeout_seconds", self.timeout_seconds);
        Value::Object(o)
    }
}
impl FromValue for SendArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
            prompt: get_str(o, "prompt"),
            no_wait: get_opt_bool(o, "no_wait"),
            timeout_seconds: get_opt_f64(o, "timeout_seconds"),
        }
    }
}

#[derive(Clone, Default)]
pub struct WaitArgs {
    pub name: String,
    pub timeout_seconds: Option<f64>,
}
impl ToValue for WaitArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        put_opt_f64(&mut o, "timeout_seconds", self.timeout_seconds);
        Value::Object(o)
    }
}
impl FromValue for WaitArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
            timeout_seconds: get_opt_f64(o, "timeout_seconds"),
        }
    }
}

#[derive(Clone, Default)]
pub struct TurnOutcome {
    pub id: String,
    pub name: String,
    pub turn: i64,
    pub status: String,
    pub took: Option<String>,
    pub note: Option<String>,
    pub text: Option<String>,
    pub screen: Option<String>,
    pub exit_code: i64,
}
impl ToValue for TurnOutcome {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        put_str(&mut o, "name", &self.name);
        put_i64(&mut o, "turn", self.turn);
        put_str(&mut o, "status", &self.status);
        put_opt_str(&mut o, "took", &self.took);
        put_opt_str(&mut o, "note", &self.note);
        put_opt_str(&mut o, "text", &self.text);
        put_opt_str(&mut o, "screen", &self.screen);
        put_i64(&mut o, "exit_code", self.exit_code);
        Value::Object(o)
    }
}
impl FromValue for TurnOutcome {
    fn from_obj(o: &Object) -> Self {
        Self {
            id: get_str(o, "id"),
            name: get_str(o, "name"),
            turn: get_i64(o, "turn"),
            status: get_str(o, "status"),
            took: get_opt_str(o, "took"),
            note: get_opt_str(o, "note"),
            text: get_opt_str(o, "text"),
            screen: get_opt_str(o, "screen"),
            exit_code: get_i64(o, "exit_code"),
        }
    }
}

#[derive(Clone, Default)]
pub struct ResultArgs {
    pub name: String,
    pub turn: Option<i64>,
}
impl ToValue for ResultArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        put_opt_i64(&mut o, "turn", self.turn);
        Value::Object(o)
    }
}
impl FromValue for ResultArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
            turn: get_opt_i64(o, "turn"),
        }
    }
}

#[derive(Clone, Default)]
pub struct ResultResponse {
    pub id: String,
    pub turn: i64,
    pub text: String,
}
impl ToValue for ResultResponse {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        put_i64(&mut o, "turn", self.turn);
        put_str(&mut o, "text", &self.text);
        Value::Object(o)
    }
}
impl FromValue for ResultResponse {
    fn from_obj(o: &Object) -> Self {
        Self {
            id: get_str(o, "id"),
            turn: get_i64(o, "turn"),
            text: get_str(o, "text"),
        }
    }
}

#[derive(Clone, Default)]
pub struct SteerArgs {
    pub name: String,
    pub text: String,
}
impl ToValue for SteerArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        put_str(&mut o, "text", &self.text);
        Value::Object(o)
    }
}
impl FromValue for SteerArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
            text: get_str(o, "text"),
        }
    }
}

#[derive(Clone, Default)]
pub struct NameArgs {
    pub name: String,
}
impl ToValue for NameArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        Value::Object(o)
    }
}
impl FromValue for NameArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
        }
    }
}

#[derive(Clone, Default)]
pub struct CloseResult {
    pub id: String,
}
impl ToValue for CloseResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        Value::Object(o)
    }
}
impl FromValue for CloseResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            id: get_str(o, "id"),
        }
    }
}

#[derive(Clone, Default)]
pub struct LsResult {
    pub subagents: Vec<AgentRecord>,
}
impl ToValue for LsResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        o.insert("subagents".into(), agents_to_array(&self.subagents));
        Value::Object(o)
    }
}
impl FromValue for LsResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            subagents: agents_from_obj(o, "subagents"),
        }
    }
}

#[derive(Clone, Default)]
pub struct PeekArgs {
    pub name: String,
    pub lines: Option<i64>,
}
impl ToValue for PeekArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        put_opt_i64(&mut o, "lines", self.lines);
        Value::Object(o)
    }
}
impl FromValue for PeekArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
            lines: get_opt_i64(o, "lines"),
        }
    }
}

#[derive(Clone, Default)]
pub struct PeekResult {
    pub agent: AgentRecord,
    pub screen: String,
}
impl ToValue for PeekResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        o.insert("agent".into(), self.agent.to_value());
        put_str(&mut o, "screen", &self.screen);
        Value::Object(o)
    }
}
impl FromValue for PeekResult {
    fn from_obj(o: &Object) -> Self {
        let agent = match o.get("agent") {
            Some(Value::Object(ao)) => AgentRecord::from_obj(ao),
            _ => AgentRecord::default(),
        };
        Self {
            agent,
            screen: get_str(o, "screen"),
        }
    }
}

#[derive(Clone, Default)]
pub struct AnswerArgs {
    pub name: String,
    pub text: Option<String>,
    pub keys: Option<Vec<String>>,
}
impl ToValue for AnswerArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "name", &self.name);
        put_opt_str(&mut o, "text", &self.text);
        put_opt_str_vec(&mut o, "keys", &self.keys);
        Value::Object(o)
    }
}
impl FromValue for AnswerArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            name: get_str(o, "name"),
            text: get_opt_str(o, "text"),
            keys: get_opt_str_vec(o, "keys"),
        }
    }
}

#[derive(Clone, Default)]
pub struct AnswerResult {
    pub screen: String,
}
impl ToValue for AnswerResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "screen", &self.screen);
        Value::Object(o)
    }
}
impl FromValue for AnswerResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            screen: get_str(o, "screen"),
        }
    }
}

#[derive(Clone, Default)]
pub struct StartMainArgs {
    pub cli: Option<String>,
    pub profile: Option<String>,
    pub backend: Option<String>,
    pub session: Option<String>,
    pub dir: Option<String>,
    pub prompt: Option<String>,
    pub name: Option<String>,
}
impl ToValue for StartMainArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_opt_str(&mut o, "cli", &self.cli);
        put_opt_str(&mut o, "profile", &self.profile);
        put_opt_str(&mut o, "backend", &self.backend);
        put_opt_str(&mut o, "session", &self.session);
        put_opt_str(&mut o, "dir", &self.dir);
        put_opt_str(&mut o, "prompt", &self.prompt);
        put_opt_str(&mut o, "name", &self.name);
        Value::Object(o)
    }
}
impl FromValue for StartMainArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            cli: get_opt_str(o, "cli"),
            profile: get_opt_str(o, "profile"),
            backend: get_opt_str(o, "backend"),
            session: get_opt_str(o, "session"),
            dir: get_opt_str(o, "dir"),
            prompt: get_opt_str(o, "prompt"),
            name: get_opt_str(o, "name"),
        }
    }
}

#[derive(Clone, Default)]
pub struct StartMainResult {
    pub id: String,
    pub agent: String,
    pub address: String,
}
impl ToValue for StartMainResult {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "id", &self.id);
        put_str(&mut o, "agent", &self.agent);
        put_str(&mut o, "address", &self.address);
        Value::Object(o)
    }
}
impl FromValue for StartMainResult {
    fn from_obj(o: &Object) -> Self {
        Self {
            id: get_str(o, "id"),
            agent: get_str(o, "agent"),
            address: get_str(o, "address"),
        }
    }
}

#[derive(Clone, Default)]
pub struct HerdrEventArgs {
    pub event: String,
    pub pane_id: Option<String>,
}
impl ToValue for HerdrEventArgs {
    fn to_value(&self) -> Value {
        let mut o = Object::new();
        put_str(&mut o, "event", &self.event);
        put_opt_str(&mut o, "pane_id", &self.pane_id);
        Value::Object(o)
    }
}
impl FromValue for HerdrEventArgs {
    fn from_obj(o: &Object) -> Self {
        Self {
            event: get_str(o, "event"),
            pane_id: get_opt_str(o, "pane_id"),
        }
    }
}

#[derive(Clone, Default)]
pub struct EmptyResult {}
impl ToValue for EmptyResult {
    fn to_value(&self) -> Value {
        Value::Object(Object::new())
    }
}
impl FromValue for EmptyResult {
    fn from_obj(_: &Object) -> Self {
        Self {}
    }
}

// --- Framing helpers (non-generic over Value) ---

pub fn write_message<W: Write, T: ToValue>(w: &mut W, msg: &T) -> Result<(), String> {
    write_value_line(w, &msg.to_value())
}

fn write_value_line(w: &mut dyn Write, val: &Value) -> Result<(), String> {
    let mut line = json::to_string(val);
    line.push('\n');
    w.write_all(line.as_bytes())
        .map_err(|e| format!("write ipc message: {e}"))
}

pub fn read_request<R: Read>(r: R) -> Result<Request, String> {
    let mut br = BufReader::new(r.take(MAX_MESSAGE_BYTES));
    let mut line = String::new();
    let n = br
        .read_line(&mut line)
        .map_err(|e| format!("read ipc message: {e}"))?;
    if n == 0 {
        return Err("EOF".into());
    }
    let val = json::from_str::<Value>(line.trim_end_matches(['\r', '\n']))
        .map_err(|e| format!("decode ipc message: {e}"))?;
    Request::from_value(Some(val))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn profile_dto_serializes_use_key() {
        let dto = ProfileDto {
            name: "claude".into(),
            kind: "claude".into(),
            args: vec!["--permission-mode".into(), "auto".into()],
            after_start: vec![],
            r#use: "general coding".into(),
        };
        let s = json::to_string(&dto.to_value());
        assert!(s.contains(r#""use":"general coding""#), "got: {s}");
        assert!(!s.contains("r#use"), "got: {s}");
        let val = json::from_str::<Value>(&s).unwrap();
        let roundtrip = ProfileDto::from_value(Some(val)).unwrap();
        assert_eq!(roundtrip.r#use, "general coding");
    }
}
