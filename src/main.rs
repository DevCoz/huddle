mod backend;
mod client;
mod config;
mod daemon;
mod hub;
mod ipc;
mod mcp;
mod paths;
mod util;
mod version;

use client::CallError;
use ipc::{
    AgentRecord, AgentsResult, MeArgs, PeersArgs, PeersResult, ProfilesResult, StatusResult,
    OP_AGENTS, OP_ME, OP_PEERS, OP_PROFILES, OP_STATUS,
};
use miniserde::json::{self, Array, Value};
use std::env;
use std::io::{self, Write};
use std::process;

enum CliErr {
    Exit { code: i32, msg: String },
    Call(CallError),
    Msg(String),
}

impl From<CallError> for CliErr {
    fn from(e: CallError) -> Self {
        CliErr::Call(e)
    }
}

impl From<String> for CliErr {
    fn from(s: String) -> Self {
        CliErr::Msg(s)
    }
}

fn main() {
    let args: Vec<String> = env::args().collect();
    if args.len() < 2 {
        print_usage(&mut io::stderr());
        process::exit(2);
    }

    let cmd = args[1].as_str();
    let rest = &args[2..];

    if !is_local_command(cmd) && !cmd.starts_with('-') {
        if let Err(msg) = check_codex_shared_server() {
            eprintln!("{msg}");
            process::exit(1);
        }
    }

    let res: Result<(), CliErr> = match cmd {
        "version" | "--version" | "-v" => {
            println!("{}", version::version());
            Ok(())
        }
        "up" => {
            println!(
                "huddle up is no longer needed; the huddle daemon starts automatically (run: huddle status)"
            );
            Ok(())
        }
        "attach" => {
            println!(
                "huddle attach is no longer needed; open herdr-app to view your agents (or run: herdr session attach for legacy herdr)"
            );
            Ok(())
        }
        "daemon" => daemon::run(version::version()).map_err(CliErr::Msg),
        "status" => run_status(),
        "agents" => run_agents(),
        "profiles" => run_profiles(rest),
        "me" => run_me(rest),
        "peers" => run_peers(rest, false),
        "find" => run_peers(rest, true),
        "mcp-url" => run_mcp_url(),
        "help" | "-h" | "--help" => {
            print_usage(&mut io::stdout());
            Ok(())
        }
        _ => {
            eprintln!("unknown subcommand {cmd:?}\n");
            print_usage(&mut io::stderr());
            process::exit(2);
        }
    };

    if let Err(err) = res {
        match err {
            CliErr::Exit { code, msg } => {
                if !msg.is_empty() {
                    eprintln!("{msg}");
                }
                process::exit(code);
            }
            CliErr::Call(CallError::Refused(msg)) => {
                eprintln!("huddle: {msg}");
                process::exit(1);
            }
            CliErr::Call(CallError::Other(msg)) | CliErr::Msg(msg) => {
                eprintln!("huddle {cmd}: {msg}");
                process::exit(1);
            }
        }
    }
}

fn is_local_command(cmd: &str) -> bool {
    matches!(
        cmd,
        "version"
            | "help"
            | "daemon"
            | "mcp-url"
            | "mcp"
            | "profiles"
            | "install"
            | "uninstall"
            | "doctor"
            | "selftest"
            | "up"
            | "attach"
            | "_startup"
            | "_detected"
            | "_closed"
    )
}

fn check_codex_shared_server() -> Result<(), &'static str> {
    let inside = env::var_os("HC_TERMINAL_ID").is_some_and(|v| !v.is_empty())
        || env::var_os("HERDR_PANE_ID").is_some_and(|v| !v.is_empty())
        || env::var_os("HUDDLE_ID").is_some_and(|v| !v.is_empty());
    let has_codex_thread = env::var_os("CODEX_THREAD_ID").is_some_and(|v| !v.is_empty());
    if !inside && has_codex_thread {
        return Err(
            "huddle: this Codex session gives its commands no herdr-app terminal (HC_TERMINAL_ID is unset), so huddle cannot tell which agent you are. If this Codex runs in herdr-app, its session is running in Codex's shared background server: start Codex with --no-daemon (or ask your user to turn off Codex's background server) and restart this Codex.",
        );
    }
    Ok(())
}

fn print_usage(w: &mut dyn Write) {
    let _ = writeln!(w, "usage: huddle <command> [args]");
    let _ = writeln!(w);
    let _ = writeln!(w, "commands:");
    let _ = writeln!(
        w,
        "  version                                         print huddle version"
    );
    let _ = writeln!(
        w,
        "  daemon                                          run the huddle daemon in the foreground"
    );
    let _ = writeln!(
        w,
        "  status                                          show daemon status (starts daemon if not running)"
    );
    let _ = writeln!(
        w,
        "  agents                                          list live hc terminals/agents"
    );
    let _ = writeln!(
        w,
        "  me [--charter X] [--doing X] [--json]           show or set your charter and what you are doing"
    );
    let _ = writeln!(
        w,
        "  peers [words...] [--json]                       list main agents and their charters"
    );
    let _ = writeln!(
        w,
        "  find <words...> [--json]                        find main agents matching words"
    );
    let _ = writeln!(
        w,
        "  profiles [--json]                               list installed subagent profiles"
    );
    let _ = writeln!(
        w,
        "  mcp-url                                         print the MCP URL with auth token in the path"
    );
}

fn format_uptime(secs: i64) -> String {
    let s = secs.max(0);
    let h = s / 3600;
    let m = (s % 3600) / 60;
    let rem = s % 60;
    if h > 0 {
        format!("{h}h{m}m{rem}s")
    } else if m > 0 {
        format!("{m}m{rem}s")
    } else {
        format!("{rem}s")
    }
}

fn run_status() -> Result<(), CliErr> {
    let st: StatusResult = client::call::<(), StatusResult>(OP_STATUS, None)?;
    println!("pid:     {}", st.pid);
    println!("version: {}", st.version);
    println!("uptime:  {}", format_uptime(st.uptime_seconds));
    println!("socket:  {}", st.socket_path);
    println!("mcp:     {}", st.mcp_url);
    Ok(())
}

fn run_agents() -> Result<(), CliErr> {
    let res: AgentsResult = client::call::<(), AgentsResult>(OP_AGENTS, None)?;
    if res.agents.is_empty() {
        println!("No live agents.");
        return Ok(());
    }

    let mut rows: Vec<[String; 7]> = Vec::with_capacity(res.agents.len() + 1);
    rows.push([
        "ADDRESS".into(),
        "NAME".into(),
        "PROGRAM".into(),
        "FOLDER".into(),
        "STATUS".into(),
        "DOING".into(),
        "PARENT".into(),
    ]);
    for a in &res.agents {
        rows.push([
            dash_empty(&a.address),
            dash_empty(&a.name),
            dash_empty(&a.program),
            dash_empty(&a.folder),
            dash_empty(&a.status),
            dash_empty(&one_line(&a.doing)),
            dash_empty(&a.parent),
        ]);
    }

    let mut widths = [0usize; 7];
    for row in &rows {
        for (i, cell) in row.iter().enumerate() {
            widths[i] = widths[i].max(cell.chars().count());
        }
    }
    for row in &rows {
        let mut line = String::new();
        for (i, cell) in row.iter().enumerate() {
            if i > 0 {
                line.push_str("  ");
            }
            line.push_str(cell);
            if i + 1 < row.len() {
                let pad = widths[i].saturating_sub(cell.chars().count());
                for _ in 0..pad {
                    line.push(' ');
                }
            }
        }
        println!("{line}");
    }
    Ok(())
}

fn run_profiles(args: &[String]) -> Result<(), CliErr> {
    let mut want_json = false;
    for arg in args {
        match arg.as_str() {
            "--json" => want_json = true,
            "-h" | "--help" => {
                println!("usage: huddle profiles [--json]");
                return Ok(());
            }
            _ => {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: format!("huddle profiles: unexpected argument {arg:?}"),
                });
            }
        }
    }

    let res: ProfilesResult = client::call::<(), ProfilesResult>(OP_PROFILES, None)?;
    if want_json {
        let encoded = json::to_string(&res.profiles);
        let val = json::from_str::<Value>(&encoded).unwrap_or(Value::Array(Array::new()));
        println!("{}", util::pretty_json(&val));
        return Ok(());
    }
    if res.profiles.is_empty() {
        println!("(no profiles)");
        return Ok(());
    }
    for p in &res.profiles {
        println!("{}  ({})\n    {}", p.name, p.kind, p.r#use);
    }
    Ok(())
}

fn run_me(args: &[String]) -> Result<(), CliErr> {
    let mut charter: Option<String> = None;
    let mut doing: Option<String> = None;
    let mut want_json = false;

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--json" {
            want_json = true;
        } else if arg == "--charter" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle me: --charter requires a value".into(),
                });
            }
            i += 1;
            charter = Some(args[i].clone());
        } else if let Some(v) = arg.strip_prefix("--charter=") {
            charter = Some(v.to_string());
        } else if arg == "--doing" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle me: --doing requires a value".into(),
                });
            }
            i += 1;
            doing = Some(args[i].clone());
        } else if let Some(v) = arg.strip_prefix("--doing=") {
            doing = Some(v.to_string());
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle me [--charter X] [--doing X] [--json]");
            return Ok(());
        } else {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle me: unexpected argument {arg:?}"),
            });
        }
        i += 1;
    }

    let req_args = MeArgs { charter, doing };
    let rec: AgentRecord = client::call(OP_ME, Some(&req_args))?;
    if want_json {
        println!("{}", util::pretty_json(&rec.to_json_value()));
        return Ok(());
    }
    if rec.tier == "sub" {
        println!("{}", format_sub(&rec));
    } else {
        println!("{}", format_main(&rec, &rec.id, false));
    }
    Ok(())
}

fn run_peers(args: &[String], require_query: bool) -> Result<(), CliErr> {
    let mut want_json = false;
    let mut query: Vec<String> = Vec::new();
    let cmd_name = if require_query { "find" } else { "peers" };

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            query.extend(args[i + 1..].iter().cloned());
            break;
        } else if arg == "--json" {
            want_json = true;
        } else if arg == "-h" || arg == "--help" {
            if require_query {
                println!("usage: huddle find <words...> [--json]");
            } else {
                println!("usage: huddle peers [words...] [--json]");
            }
            return Ok(());
        } else if arg.starts_with('-') {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle {cmd_name}: unknown flag {arg:?}"),
            });
        } else {
            query.push(args[i].clone());
        }
        i += 1;
    }

    if require_query && query.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle find <words...> [--json]".into(),
        });
    }

    let req_args = PeersArgs {
        query: if query.is_empty() { None } else { Some(query) },
    };
    let res: PeersResult = client::call(OP_PEERS, Some(&req_args))?;
    if want_json {
        let mut arr = Array::new();
        for a in &res.agents {
            arr.push(a.to_json_value());
        }
        println!("{}", util::pretty_json(&Value::Array(arr)));
        return Ok(());
    }
    if res.agents.is_empty() {
        println!("(no main agents)");
        return Ok(());
    }
    let show_session = res.scope.is_empty();
    for a in &res.agents {
        println!("{}", format_main(a, &res.you, show_session));
    }
    Ok(())
}

fn run_mcp_url() -> Result<(), CliErr> {
    let token_path = paths::token_path()?;
    let token = mcp::load_or_create_token(&token_path)?;
    let port = paths::mcp_port()?;
    println!("http://127.0.0.1:{port}/mcp/{token}");
    Ok(())
}

fn format_main(rec: &AgentRecord, you: &str, show_session: bool) -> String {
    let you_suffix = if !you.is_empty() && rec.id == you {
        " (you)"
    } else {
        ""
    };
    let mut out = if show_session && !rec.scope.is_empty() {
        format!(
            "{}{}  [{}, {}, {}]  {}",
            rec.id, you_suffix, rec.kind, rec.state, rec.scope, rec.project
        )
    } else {
        format!(
            "{}{}  [{}, {}]  {}",
            rec.id, you_suffix, rec.kind, rec.state, rec.project
        )
    };
    if !rec.charter.is_empty() {
        out.push_str(&format!("\n    charter: {}", rec.charter));
    }
    if !rec.doing.is_empty() {
        out.push_str(&format!("\n    doing:   {}", rec.doing));
    }
    out
}

fn format_sub(rec: &AgentRecord) -> String {
    let mut out = format!(
        "{}  [{}, {}]  no turn",
        hub::short_name(&rec.id),
        rec.profile,
        rec.state
    );
    if !rec.description.is_empty() {
        out.push_str(&format!("\n    {}", rec.description));
    }
    if !rec.doing.is_empty() {
        out.push_str(&format!("\n    doing: {}", rec.doing));
    }
    out
}

fn dash_empty(s: &str) -> String {
    if s.trim().is_empty() {
        "-".to_string()
    } else {
        s.to_string()
    }
}

fn one_line(s: &str) -> String {
    s.replace("\r\n", " ")
        .replace(['\n', '\t'], " ")
        .trim()
        .to_string()
}
