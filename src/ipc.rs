use miniserde::json::{self, Value};
use miniserde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::env;
use std::io::{BufRead, BufReader, Read, Write};

pub const OP_STATUS: &str = "status";
pub const OP_AGENTS: &str = "agents";
pub const OP_ME: &str = "me";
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

#[derive(Serialize, Deserialize, Clone, Default)]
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

#[derive(Serialize, Deserialize)]
pub struct Request {
    pub op: String,
    pub args: Option<Value>,
    pub from: FromInfo,
    pub via: Option<String>,
}

#[derive(Serialize, Deserialize, Clone)]
pub struct IpcError {
    pub code: String,
    pub message: String,
}

#[derive(Serialize, Deserialize)]
pub struct Response {
    pub ok: bool,
    pub result: Option<Value>,
    pub error: Option<IpcError>,
}

impl Response {
    pub fn ok<T: Serialize>(val: &T) -> Self {
        Self::ok_json(json::to_string(val))
    }

    fn ok_json(encoded: String) -> Self {
        let parsed = json::from_str::<Value>(&encoded).ok();
        Self {
            ok: true,
            result: parsed,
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

#[derive(Serialize, Deserialize, Clone)]
pub struct StatusResult {
    pub pid: u32,
    pub version: String,
    pub started_at: String,
    pub uptime_seconds: i64,
    pub socket_path: String,
    pub mcp_url: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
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

#[derive(Serialize, Deserialize, Clone)]
pub struct AgentsResult {
    pub agents: Vec<Terminal>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct ProfileDto {
    pub name: String,
    pub kind: String,
    pub args: Vec<String>,
    pub after_start: Vec<String>,
    #[serde(rename = "use")]
    pub r#use: String,
}

#[derive(Serialize, Deserialize, Clone)]
pub struct ProfilesResult {
    pub profiles: Vec<ProfileDto>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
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
        let mut obj = miniserde::json::Object::new();
        obj.insert(
            "n".into(),
            Value::Number(miniserde::json::Number::I64(self.n)),
        );
        obj.insert("status".into(), Value::String(self.status.clone()));
        obj.insert(
            "started".into(),
            Value::Number(miniserde::json::Number::F64(self.started)),
        );
        if let Some(ended) = self.ended {
            if ended != 0.0 {
                obj.insert(
                    "ended".into(),
                    Value::Number(miniserde::json::Number::F64(ended)),
                );
            }
        }
        if let Some(ref origin) = self.origin {
            if !origin.is_empty() {
                obj.insert("origin".into(), Value::String(origin.clone()));
            }
        }
        if let Some(ref note) = self.note {
            if !note.is_empty() {
                obj.insert("note".into(), Value::String(note.clone()));
            }
        }
        if let Some(ref result) = self.result {
            if !result.is_empty() {
                obj.insert("result".into(), Value::String(result.clone()));
            }
        }
        if let Some(ref took) = self.took {
            if !took.is_empty() {
                obj.insert("took".into(), Value::String(took.clone()));
            }
        }
        Value::Object(obj)
    }
}

#[derive(Serialize, Deserialize, Clone, Default)]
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
    /// Convert to JSON Value omitting empty optional fields to match Go's `omitempty`.
    pub fn to_json_value(&self) -> Value {
        let mut obj = miniserde::json::Object::new();
        obj.insert("id".into(), Value::String(self.id.clone()));
        if !self.backend.is_empty() {
            obj.insert("backend".into(), Value::String(self.backend.clone()));
        }
        if !self.session.is_empty() {
            obj.insert("session".into(), Value::String(self.session.clone()));
        }
        if !self.scope.is_empty() {
            obj.insert("scope".into(), Value::String(self.scope.clone()));
        }
        obj.insert("tier".into(), Value::String(self.tier.clone()));
        obj.insert("kind".into(), Value::String(self.kind.clone()));
        if !self.profile.is_empty() {
            obj.insert("profile".into(), Value::String(self.profile.clone()));
        }
        if !self.parent.is_empty() {
            obj.insert("parent".into(), Value::String(self.parent.clone()));
        }
        obj.insert("terminal".into(), Value::String(self.terminal.clone()));
        obj.insert("project".into(), Value::String(self.project.clone()));
        obj.insert("cwd".into(), Value::String(self.cwd.clone()));
        obj.insert("state".into(), Value::String(self.state.clone()));
        obj.insert("charter".into(), Value::String(self.charter.clone()));
        obj.insert("doing".into(), Value::String(self.doing.clone()));
        if !self.description.is_empty() {
            obj.insert("description".into(), Value::String(self.description.clone()));
        }
        if self.turn_count != 0 {
            obj.insert(
                "turn_count".into(),
                Value::Number(miniserde::json::Number::I64(self.turn_count)),
            );
        }
        if let Some(ref turn) = self.turn {
            obj.insert("turn".into(), turn.to_json_value());
        }
        Value::Object(obj)
    }
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct MeArgs {
    pub charter: Option<String>,
    pub doing: Option<String>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct PeersArgs {
    pub query: Option<Vec<String>>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct PeersResult {
    pub you: String,
    pub scope: String,
    pub agents: Vec<AgentRecord>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct TellArgs {
    pub to: String,
    pub text: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct TellResult {
    pub to: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct AskArgs {
    pub to: String,
    pub text: String,
    pub no_wait: Option<bool>,
    pub timeout_seconds: Option<f64>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct AskResult {
    pub id: String,
    pub to: String,
    pub reply: String,
    pub timed_out: bool,
    pub queued: bool,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct ReplyArgs {
    pub id: String,
    pub text: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct ReplyResult {
    pub id: String,
    pub from: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct SpawnArgs {
    pub profile: String,
    pub name: String,
    pub description: Option<String>,
    pub dir: Option<String>,
    pub prompt: String,
    pub no_wait: Option<bool>,
    pub timeout_seconds: Option<f64>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct SendArgs {
    pub name: String,
    pub prompt: String,
    pub no_wait: Option<bool>,
    pub timeout_seconds: Option<f64>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct WaitArgs {
    pub name: String,
    pub timeout_seconds: Option<f64>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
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

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct ResultArgs {
    pub name: String,
    pub turn: Option<i64>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct ResultResponse {
    pub id: String,
    pub turn: i64,
    pub text: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct SteerArgs {
    pub name: String,
    pub text: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct NameArgs {
    pub name: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct CloseResult {
    pub id: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct LsResult {
    pub subagents: Vec<AgentRecord>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct PeekArgs {
    pub name: String,
    pub lines: Option<i64>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct PeekResult {
    pub agent: AgentRecord,
    pub screen: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct AnswerArgs {
    pub name: String,
    pub text: Option<String>,
    pub keys: Option<Vec<String>>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct AnswerResult {
    pub screen: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct StartMainArgs {
    pub cli: Option<String>,
    pub profile: Option<String>,
    pub backend: Option<String>,
    pub session: Option<String>,
    pub dir: Option<String>,
    pub prompt: Option<String>,
    pub name: Option<String>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct StartMainResult {
    pub id: String,
    pub agent: String,
    pub address: String,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct HerdrEventArgs {
    pub event: String,
    pub pane_id: Option<String>,
}

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct EmptyResult {}

pub fn write_message<W: Write, T: Serialize>(w: &mut W, msg: &T) -> Result<(), String> {
    let mut line = json::to_string(msg);
    line.push('\n');
    w.write_all(line.as_bytes())
        .map_err(|e| format!("write ipc message: {e}"))
}

pub fn read_message<R: Read, T: Deserialize>(r: R) -> Result<T, String> {
    let mut br = BufReader::new(r.take(MAX_MESSAGE_BYTES));
    let mut line = String::new();
    let n = br
        .read_line(&mut line)
        .map_err(|e| format!("read ipc message: {e}"))?;
    if n == 0 {
        return Err("EOF".into());
    }
    json::from_str::<T>(line.trim_end_matches(['\r', '\n']))
        .map_err(|e| format!("decode ipc message: {e}"))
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
        let s = json::to_string(&dto);
        assert!(s.contains(r#""use":"general coding""#), "got: {s}");
        assert!(!s.contains("r#use"), "got: {s}");
        let roundtrip: ProfileDto = json::from_str(&s).unwrap();
        assert_eq!(roundtrip.r#use, "general coding");
    }
}
