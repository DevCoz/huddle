mod adapters;
mod backend;
mod caller;
mod client;
mod command_layer;
mod config;
mod daemon;
mod http;
mod hub;
mod ipc;
mod mcp;
mod messages;
mod paths;
mod screen;
mod subagents;
mod transcript;
mod util;
mod version;

use client::CallError;
use ipc::{
    AgentRecord, AgentsResult, AnswerArgs, AnswerResult, AskArgs, AskResult, CloseResult,
    EmptyResult, HerdrEventArgs, LsResult, MeArgs, NameArgs, PeekArgs, PeekResult, PeersArgs,
    PeersResult, ProfilesResult, ReplyArgs, ReplyResult, ResultArgs, ResultResponse, SendArgs,
    SpawnArgs, StartMainArgs, StartMainResult, StatusResult, SteerArgs, TellArgs, TellResult,
    TurnOutcome, WaitArgs, OP_AGENTS, OP_ANSWER, OP_ASK, OP_CLOSE, OP_HERDR_EVENT, OP_LS, OP_ME,
    OP_PEEK, OP_PEERS, OP_PROFILES, OP_REPLY, OP_RESULT, OP_SEND, OP_SPAWN, OP_START_MAIN,
    OP_STATUS, OP_STEER, OP_STOP, OP_TELL, OP_WAIT,
};
use miniserde::json::{self, Array, Value};
use std::env;
use std::io::{self, Read, Write};
use std::path::Path;
use std::process;
use std::time::Duration;

const EXIT_TIMEOUT: i32 = subagents::EXIT_TIMEOUT as i32;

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
        "spawn" => run_spawn(rest),
        "send" => run_send(rest),
        "wait" => run_wait(rest),
        "result" => run_result(rest),
        "steer" => run_steer(rest),
        "stop" => run_stop(rest),
        "close" => run_close(rest),
        "ls" => run_ls(rest),
        "peek" => run_peek(rest),
        "answer" => run_answer(rest),
        "me" => run_me(rest),
        "peers" => run_peers(rest, false),
        "find" => run_peers(rest, true),
        "tell" => run_tell(rest),
        "ask" => run_ask(rest),
        "reply" => run_reply(rest),
        "claude" | "codex" | "kimi" | "grok" | "agy" => run_start_main(cmd, rest),
        "_startup" => run_herdr_hook("startup"),
        "_detected" => run_herdr_hook("detected"),
        "_closed" => run_herdr_hook("closed"),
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
            CliErr::Call(CallError::Cancelled) => {
                process::exit(130);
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

const CODEX_SHARED_SERVER_MSG: &str = "huddle: this Codex session gives its commands no herdr-app terminal (HC_TERMINAL_ID is unset), so huddle cannot tell which agent you are. If this Codex runs in herdr-app, its session is running in Codex's shared background server: start Codex with --no-daemon (or ask your user to turn off Codex's background server) and restart this Codex.";

fn check_codex_shared_server() -> Result<(), &'static str> {
    let inside = env::var_os("HC_TERMINAL_ID").is_some_and(|v| !v.is_empty())
        || env::var_os("HERDR_PANE_ID").is_some_and(|v| !v.is_empty())
        || env::var_os("HUDDLE_ID").is_some_and(|v| !v.is_empty());
    let has_codex_thread = env::var_os("CODEX_THREAD_ID").is_some_and(|v| !v.is_empty());
    if !inside && has_codex_thread {
        return Err(CODEX_SHARED_SERVER_MSG);
    }
    Ok(())
}

const USAGE_TEXT: &str = "\
usage: huddle <command> [args]

commands:
  version                                         print huddle version
  daemon                                          run the huddle daemon in the foreground
  status                                          show daemon status (starts daemon if not running)
  agents                                          list live terminals/agents
  me [--charter X] [--doing X] [--json]           show or set your charter and what you are doing
  peers [words...] [--json]                       list main agents and their charters
  find <words...> [--json]                        find main agents matching words
  tell <to> [text...]                             send a one-way message to a main agent
  ask <to> [text...] [--no-wait] [--timeout S]    ask a main agent and wait for its reply
  reply <qid> [text...]                           answer a question addressed to you
  profiles [--json]                               list installed subagent profiles
  spawn <profile> -n NAME [-d DESC] [-C DIR] [--no-wait] [--timeout S] [prompt...]
                                                  start a subagent and run turn 1
  send NAME [--no-wait] [--timeout S] [prompt...] run the next turn on a subagent
  wait NAME [--timeout S]                         wait for a subagent's current turn
  result NAME [N | --turn N]                      print a subagent's saved turn output
  steer NAME [text...]                            add a note to a subagent mid-turn
  stop NAME                                       interrupt a subagent's running turn
  close NAME                                      end and remove a subagent
  ls [--json]                                     list your live subagents
  peek NAME [-n LINES]                            show a subagent's screen
  answer NAME [keys...] [--text T]                answer a subagent's blocking dialog
  <cli> [-C DIR] [-n NAME] [--profile P] [--session herdr-app|NAME] [prompt...]
                                                  start a main agent (claude, codex, kimi, grok, agy)
  mcp-url                                         print the MCP URL with auth token in the path
";

fn print_usage(w: &mut dyn Write) {
    let _ = w.write_all(USAGE_TEXT.as_bytes());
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

    if let Some(notice) = config::legacy_toml_notice() {
        eprintln!("{notice}");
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

fn run_tell(args: &[String]) -> Result<(), CliErr> {
    if args.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle tell <to> [text...]".into(),
        });
    }
    if args[0] == "-h" || args[0] == "--help" {
        println!("usage: huddle tell <to> [text...]");
        return Ok(());
    }
    let to = args[0].clone();
    let text = read_message_text(&args[1..])?;

    let res: TellResult = client::call(OP_TELL, Some(&TellArgs { to, text }))?;
    eprintln!(
        "[huddle] message for {} queued; it arrives when {} is idle and its input box is empty",
        res.to, res.to
    );
    Ok(())
}

fn run_ask(args: &[String]) -> Result<(), CliErr> {
    let mut no_wait = false;
    let mut timeout_sec: f64 = 0.0;
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            pos.extend(args[i + 1..].iter().cloned());
            break;
        } else if arg == "--no-wait" {
            no_wait = true;
        } else if arg == "--timeout" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle ask: --timeout requires a value".into(),
                });
            }
            i += 1;
            timeout_sec = parse_nonneg_timeout("ask", &args[i])?;
        } else if let Some(raw) = arg.strip_prefix("--timeout=") {
            timeout_sec = parse_nonneg_timeout("ask", raw)?;
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle ask <to> [text...] [--no-wait] [--timeout S]");
            return Ok(());
        } else if arg.starts_with('-') && pos.is_empty() {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle ask: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if pos.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle ask <to> [text...] [--no-wait] [--timeout S]".into(),
        });
    }

    let to = pos[0].clone();
    let text = read_message_text(&pos[1..])?;
    let req = AskArgs {
        to,
        text,
        no_wait: if no_wait { Some(true) } else { None },
        timeout_seconds: if timeout_sec > 0.0 {
            Some(timeout_sec)
        } else {
            None
        },
    };

    let res: AskResult = if no_wait {
        client::call(OP_ASK, Some(&req))?
    } else {
        util::install_stop_signal();
        client::call_long(OP_ASK, Some(&req))?
    };

    if res.queued {
        eprintln!(
            "[huddle] question {} for {} queued; the reply will be delivered to you",
            res.id, res.to
        );
        return Ok(());
    }
    if res.timed_out {
        eprintln!(
            "[huddle] no reply from {} yet; it will be delivered to you when it comes ({})",
            res.to, res.id
        );
        return Err(CliErr::Exit {
            code: EXIT_TIMEOUT,
            msg: String::new(),
        });
    }

    eprintln!("[huddle] reply from {} to {}:", res.to, res.id);
    println!("{}", res.reply);
    Ok(())
}

fn run_reply(args: &[String]) -> Result<(), CliErr> {
    if args.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle reply <qid> [text...]".into(),
        });
    }
    if args[0] == "-h" || args[0] == "--help" {
        println!("usage: huddle reply <qid> [text...]");
        return Ok(());
    }
    let id = args[0].clone();
    let text = read_message_text(&args[1..])?;

    let res: ReplyResult = client::call(OP_REPLY, Some(&ReplyArgs { id, text }))?;
    let target = if res.from.is_empty() {
        "caller"
    } else {
        res.from.as_str()
    };
    eprintln!("[huddle] reply to {} sent to {target}", res.id);
    Ok(())
}

fn run_spawn(args: &[String]) -> Result<(), CliErr> {
    let mut name = String::new();
    let mut desc = String::new();
    let mut dir = String::new();
    let mut no_wait = false;
    let mut timeout_sec: f64 = 0.0;
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            pos.extend(args[i + 1..].iter().cloned());
            break;
        } else if arg == "-n" || arg == "--name" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle spawn: -n/--name requires a value".into(),
                });
            }
            i += 1;
            name = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--name=") {
            name = v.to_string();
        } else if arg == "-d" || arg == "--description" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle spawn: -d/--description requires a value".into(),
                });
            }
            i += 1;
            desc = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--description=") {
            desc = v.to_string();
        } else if arg == "-C" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle spawn: -C requires a directory".into(),
                });
            }
            i += 1;
            dir = args[i].clone();
        } else if arg == "--no-wait" {
            no_wait = true;
        } else if arg == "--timeout" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle spawn: --timeout requires a value".into(),
                });
            }
            i += 1;
            timeout_sec = parse_nonneg_timeout("spawn", &args[i])?;
        } else if let Some(raw) = arg.strip_prefix("--timeout=") {
            timeout_sec = parse_nonneg_timeout("spawn", raw)?;
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle spawn <profile> -n NAME [-d DESC] [-C DIR] [--no-wait] [--timeout S] [prompt...|stdin]");
            return Ok(());
        } else if arg.starts_with('-') && pos.len() <= 1 {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle spawn: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if pos.is_empty() || name.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle spawn <profile> -n NAME [-d DESC] [-C DIR] [--no-wait] [--timeout S] [prompt...|stdin]".into(),
        });
    }
    let profile = pos[0].clone();
    let prompt = read_message_text(&pos[1..])?;
    let req = SpawnArgs {
        profile,
        name,
        description: if desc.is_empty() { None } else { Some(desc) },
        dir: if dir.is_empty() { None } else { Some(dir) },
        prompt,
        no_wait: if no_wait { Some(true) } else { None },
        timeout_seconds: if timeout_sec > 0.0 {
            Some(timeout_sec)
        } else {
            None
        },
    };

    let out: TurnOutcome = if no_wait {
        client::call(OP_SPAWN, Some(&req))?
    } else {
        util::install_stop_signal();
        client::call_long(OP_SPAWN, Some(&req))?
    };
    if out.status == "queued" {
        eprintln!(
            "[huddle] {} starting; its answer will be delivered to you",
            out.name
        );
        return Ok(());
    }
    handle_turn_outcome(out)
}

fn run_send(args: &[String]) -> Result<(), CliErr> {
    let mut no_wait = false;
    let mut timeout_sec: f64 = 0.0;
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            pos.extend(args[i + 1..].iter().cloned());
            break;
        } else if arg == "--no-wait" {
            no_wait = true;
        } else if arg == "--timeout" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle send: --timeout requires a value".into(),
                });
            }
            i += 1;
            timeout_sec = parse_nonneg_timeout("send", &args[i])?;
        } else if let Some(raw) = arg.strip_prefix("--timeout=") {
            timeout_sec = parse_nonneg_timeout("send", raw)?;
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle send NAME [--no-wait] [--timeout S] [prompt...|stdin]");
            return Ok(());
        } else if arg.starts_with('-') && pos.len() <= 1 {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle send: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if pos.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle send NAME [--no-wait] [--timeout S] [prompt...|stdin]".into(),
        });
    }
    let name = pos[0].clone();
    let prompt = read_message_text(&pos[1..])?;
    let req = SendArgs {
        name,
        prompt,
        no_wait: if no_wait { Some(true) } else { None },
        timeout_seconds: if timeout_sec > 0.0 {
            Some(timeout_sec)
        } else {
            None
        },
    };

    let out: TurnOutcome = if no_wait {
        client::call(OP_SEND, Some(&req))?
    } else {
        util::install_stop_signal();
        client::call_long(OP_SEND, Some(&req))?
    };
    if out.status == "queued" {
        eprintln!(
            "[huddle] turn {} for {} queued; its answer will be delivered to you",
            out.turn, out.name
        );
        return Ok(());
    }
    handle_turn_outcome(out)
}

fn run_wait(args: &[String]) -> Result<(), CliErr> {
    let mut timeout_sec: f64 = 0.0;
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--timeout" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle wait: --timeout requires a value".into(),
                });
            }
            i += 1;
            timeout_sec = parse_nonneg_timeout("wait", &args[i])?;
        } else if let Some(raw) = arg.strip_prefix("--timeout=") {
            timeout_sec = parse_nonneg_timeout("wait", raw)?;
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle wait NAME [--timeout S]");
            return Ok(());
        } else if arg.starts_with('-') {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle wait: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if pos.len() != 1 {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle wait NAME [--timeout S]".into(),
        });
    }

    let req = WaitArgs {
        name: pos[0].clone(),
        timeout_seconds: if timeout_sec > 0.0 {
            Some(timeout_sec)
        } else {
            None
        },
    };
    util::install_stop_signal();
    let out: TurnOutcome = client::call_long(OP_WAIT, Some(&req))?;
    handle_turn_outcome(out)
}

fn handle_turn_outcome(out: TurnOutcome) -> Result<(), CliErr> {
    match out.status.as_str() {
        "blocked" => {
            eprintln!(
                "[huddle] {} is blocked at a dialog:\n{}\n\nAnswer with: huddle answer {} <keys>   then resume waiting with: huddle wait {}",
                out.name,
                out.screen.as_deref().unwrap_or(""),
                out.name,
                out.name
            );
            Err(CliErr::Exit {
                code: subagents::EXIT_BLOCKED as i32,
                msg: String::new(),
            })
        }
        "timeout" => {
            eprintln!(
                "[huddle] {} is still on turn {}; resume waiting with: huddle wait {}",
                out.name, out.turn, out.name
            );
            Err(CliErr::Exit {
                code: EXIT_TIMEOUT,
                msg: String::new(),
            })
        }
        _ => {
            let took = out.took.as_deref().unwrap_or("");
            let mut msg = format!(
                "[huddle] {} turn {}: {} after {took}.",
                out.name, out.turn, out.status
            );
            if let Some(ref note) = out.note {
                if !note.is_empty() {
                    msg.push(' ');
                    msg.push_str(note);
                }
            }
            eprintln!("{msg}");
            println!("{}", out.text.as_deref().unwrap_or(""));
            if out.exit_code != 0 {
                return Err(CliErr::Exit {
                    code: out.exit_code as i32,
                    msg: String::new(),
                });
            }
            Ok(())
        }
    }
}

fn run_result(args: &[String]) -> Result<(), CliErr> {
    let mut turn_n: i64 = 0;
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--turn" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle result: --turn requires a number".into(),
                });
            }
            i += 1;
            turn_n = parse_pos_int("result", "--turn", &args[i])?;
        } else if let Some(raw) = arg.strip_prefix("--turn=") {
            turn_n = parse_pos_int("result", "--turn", raw)?;
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle result NAME [N | --turn N]");
            return Ok(());
        } else if arg.starts_with('-') {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle result: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if pos.is_empty() || pos.len() > 2 {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle result NAME [N | --turn N]".into(),
        });
    }
    if pos.len() == 2 {
        turn_n = parse_pos_int("result", "turn", &pos[1])?;
    }

    let req = ResultArgs {
        name: pos[0].clone(),
        turn: if turn_n > 0 { Some(turn_n) } else { None },
    };
    let res: ResultResponse = client::call(OP_RESULT, Some(&req))?;
    println!("{}", res.text);
    Ok(())
}

fn run_steer(args: &[String]) -> Result<(), CliErr> {
    if args.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle steer NAME [text...|stdin]".into(),
        });
    }
    if args[0] == "-h" || args[0] == "--help" {
        println!("usage: huddle steer NAME [text...|stdin]");
        return Ok(());
    }
    let name = args[0].clone();
    let text = read_message_text(&args[1..])?;
    let _: EmptyResult = client::call(OP_STEER, Some(&SteerArgs { name, text }))?;
    Ok(())
}

fn run_stop(args: &[String]) -> Result<(), CliErr> {
    if args.len() != 1 || args[0] == "-h" || args[0] == "--help" {
        if args.first().is_some_and(|a| a == "-h" || a == "--help") {
            println!("usage: huddle stop NAME");
            return Ok(());
        }
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle stop NAME".into(),
        });
    }
    let _: EmptyResult = client::call(
        OP_STOP,
        Some(&NameArgs {
            name: args[0].clone(),
        }),
    )?;
    eprintln!(
        "[huddle] interrupted {}; shell commands it started may keep running",
        args[0]
    );
    Ok(())
}

fn run_peek(args: &[String]) -> Result<(), CliErr> {
    let mut lines: i64 = 30;
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "-n" || arg == "--lines" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle peek: -n/--lines requires a number".into(),
                });
            }
            i += 1;
            lines = parse_pos_int("peek", "lines", &args[i])?;
        } else if let Some(raw) = arg.strip_prefix("--lines=") {
            lines = parse_pos_int("peek", "lines", raw)?;
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle peek NAME [-n|--lines LINES]");
            return Ok(());
        } else if arg.starts_with('-') {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle peek: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if pos.len() != 1 {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle peek NAME [-n|--lines LINES]".into(),
        });
    }

    let res: PeekResult = client::call(
        OP_PEEK,
        Some(&PeekArgs {
            name: pos[0].clone(),
            lines: Some(lines),
        }),
    )?;
    println!("{}", format_sub(&res.agent));
    println!("{}", res.screen);
    Ok(())
}

fn run_answer(args: &[String]) -> Result<(), CliErr> {
    let mut text = String::new();
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            pos.extend(args[i + 1..].iter().cloned());
            break;
        } else if arg == "--text" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: "huddle answer: --text requires a value".into(),
                });
            }
            i += 1;
            text = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--text=") {
            text = v.to_string();
        } else if arg == "-h" || arg == "--help" {
            println!("usage: huddle answer NAME [keys...] [--text T]");
            return Ok(());
        } else if arg.starts_with('-') && pos.is_empty() {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle answer: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if pos.is_empty() {
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle answer NAME [keys...] [--text T]".into(),
        });
    }

    let keys = pos[1..].to_vec();
    let res: AnswerResult = client::call(
        OP_ANSWER,
        Some(&AnswerArgs {
            name: pos[0].clone(),
            text: if text.is_empty() { None } else { Some(text) },
            keys: if keys.is_empty() { None } else { Some(keys) },
        }),
    )?;
    println!("{}", res.screen);
    Ok(())
}

fn parse_pos_int(cmd: &str, label: &str, raw: &str) -> Result<i64, CliErr> {
    match raw.parse::<i64>() {
        Ok(v) if v > 0 => Ok(v),
        _ => Err(CliErr::Exit {
            code: 2,
            msg: format!("huddle {cmd}: invalid {label} {raw:?}"),
        }),
    }
}

fn run_close(args: &[String]) -> Result<(), CliErr> {
    if args.len() != 1 || args[0] == "-h" || args[0] == "--help" {
        if args.first().is_some_and(|a| a == "-h" || a == "--help") {
            println!("usage: huddle close NAME");
            return Ok(());
        }
        return Err(CliErr::Exit {
            code: 2,
            msg: "usage: huddle close NAME".into(),
        });
    }
    let res: CloseResult = client::call(
        OP_CLOSE,
        Some(&NameArgs {
            name: args[0].clone(),
        }),
    )?;
    eprintln!("[huddle] closed {}", res.id);
    Ok(())
}

fn run_ls(args: &[String]) -> Result<(), CliErr> {
    let mut want_json = false;
    for arg in args {
        match arg.as_str() {
            "--json" => want_json = true,
            "-h" | "--help" => {
                println!("usage: huddle ls [--json]");
                return Ok(());
            }
            _ => {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: format!("huddle ls: unexpected argument {arg:?}"),
                });
            }
        }
    }

    let res: LsResult = client::call::<(), LsResult>(OP_LS, None)?;
    if want_json {
        let mut arr = Array::new();
        for s in &res.subagents {
            arr.push(s.to_json_value());
        }
        println!("{}", util::pretty_json(&Value::Array(arr)));
        return Ok(());
    }
    if res.subagents.is_empty() {
        println!("(no subagents)");
        return Ok(());
    }
    for s in &res.subagents {
        println!("{}", format_sub(s));
    }
    Ok(())
}

fn run_start_main(cli: &str, args: &[String]) -> Result<(), CliErr> {
    let mut dir = String::new();
    let mut name = String::new();
    let mut profile = String::new();
    let mut backend_kind = String::new();
    let mut session = String::new();
    let mut pos: Vec<String> = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        if arg == "--" {
            pos.extend(args[i + 1..].iter().cloned());
            break;
        } else if arg == "-C" || arg == "--cwd" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: format!("huddle {cli}: {arg} requires a directory"),
                });
            }
            i += 1;
            dir = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--cwd=") {
            dir = v.to_string();
        } else if arg == "-n" || arg == "--name" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: format!("huddle {cli}: -n/--name requires a value"),
                });
            }
            i += 1;
            name = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--name=") {
            name = v.to_string();
        } else if arg == "--profile" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: format!("huddle {cli}: --profile requires a value"),
                });
            }
            i += 1;
            profile = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--profile=") {
            profile = v.to_string();
        } else if arg == "--backend" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: format!("huddle {cli}: --backend requires a value"),
                });
            }
            i += 1;
            backend_kind = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--backend=") {
            backend_kind = v.to_string();
        } else if arg == "--session" {
            if i + 1 >= args.len() {
                return Err(CliErr::Exit {
                    code: 2,
                    msg: format!("huddle {cli}: --session requires a value"),
                });
            }
            i += 1;
            session = args[i].clone();
        } else if let Some(v) = arg.strip_prefix("--session=") {
            session = v.to_string();
        } else if arg == "-h" || arg == "--help" {
            println!(
                "usage: huddle {cli} [-C DIR] [-n NAME] [--profile PROFILE] [--session herdr-app|NAME] [prompt...]"
            );
            return Ok(());
        } else if arg.starts_with('-') && pos.is_empty() {
            return Err(CliErr::Exit {
                code: 2,
                msg: format!("huddle {cli}: unknown flag {arg:?}"),
            });
        } else {
            pos.push(args[i].clone());
        }
        i += 1;
    }

    if !dir.is_empty() && !Path::new(&dir).is_absolute() && !dir.starts_with('~') {
        if let Ok(cwd) = env::current_dir() {
            dir = cwd.join(&dir).to_string_lossy().into_owned();
        }
    }

    let mut prompt = String::new();
    if !pos.is_empty() {
        prompt = pos.join(" ");
    } else if !util::is_stdin_tty() {
        let mut raw = String::new();
        if io::stdin().read_to_string(&mut raw).is_ok() {
            let text = raw.trim_end_matches(['\r', '\n']);
            if !text.trim().is_empty() {
                prompt = text.to_string();
            }
        }
    }

    let req = StartMainArgs {
        cli: Some(cli.to_string()),
        profile: if profile.is_empty() { None } else { Some(profile) },
        backend: if backend_kind.is_empty() {
            None
        } else {
            Some(backend_kind)
        },
        session: if session.is_empty() { None } else { Some(session) },
        dir: if dir.is_empty() { None } else { Some(dir) },
        prompt: if prompt.is_empty() { None } else { Some(prompt) },
        name: if name.is_empty() { None } else { Some(name) },
    };

    let res: StartMainResult =
        client::call_with_timeout(OP_START_MAIN, Some(&req), Some(Duration::from_secs(135)), false)?;
    println!("id:      {}", res.agent);
    println!("address: {}", res.address);
    Ok(())
}

fn run_herdr_hook(event: &str) -> Result<(), CliErr> {
    let mut pane_id = None;
    if event == "detected" {
        if let Ok(raw) = env::var("HERDR_PLUGIN_EVENT_JSON") {
            let trimmed = raw.trim();
            if !trimmed.is_empty() {
                if let Ok(val) = json::from_str::<Value>(trimmed) {
                    pane_id = find_json_string_key(&val, "pane_id");
                }
            }
        }
    }
    let _: EmptyResult = client::call(
        OP_HERDR_EVENT,
        Some(&HerdrEventArgs {
            event: event.to_string(),
            pane_id,
        }),
    )?;
    Ok(())
}

fn find_json_string_key(v: &Value, key: &str) -> Option<String> {
    match v {
        Value::Object(obj) => {
            if let Some(Value::String(s)) = obj.get(key) {
                if !s.is_empty() {
                    return Some(s.clone());
                }
            }
            for val in obj.values() {
                if let Some(found) = find_json_string_key(val, key) {
                    return Some(found);
                }
            }
            None
        }
        Value::Array(arr) => {
            for item in arr.iter() {
                if let Some(found) = find_json_string_key(item, key) {
                    return Some(found);
                }
            }
            None
        }
        _ => None,
    }
}

fn parse_nonneg_timeout(cmd: &str, raw: &str) -> Result<f64, CliErr> {
    match raw.parse::<f64>() {
        Ok(v) if v >= 0.0 && v.is_finite() => Ok(v),
        _ => Err(CliErr::Exit {
            code: 2,
            msg: format!("huddle {cmd}: invalid --timeout {raw:?}"),
        }),
    }
}

fn read_message_text(parts: &[String]) -> Result<String, CliErr> {
    if !parts.is_empty() {
        return Ok(parts.join(" "));
    }
    if !util::is_stdin_tty() {
        let mut raw = String::new();
        io::stdin()
            .read_to_string(&mut raw)
            .map_err(|e| CliErr::Msg(format!("read stdin: {e}")))?;
        let text = raw.trim_end_matches(['\r', '\n']);
        if !text.trim().is_empty() {
            return Ok(text.to_string());
        }
    }
    Err(CliErr::Exit {
        code: 1,
        msg: "huddle: give the text as an argument or on stdin (heredoc)".into(),
    })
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
    let turn_state = match rec.turn {
        Some(ref t) if t.n > 0 => format!(
            "turn {} {} {}",
            t.n,
            t.status,
            t.took.as_deref().unwrap_or("")
        ),
        _ => "no turn".to_string(),
    };
    let mut out = format!(
        "{}  [{}, {}]  {turn_state}",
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
