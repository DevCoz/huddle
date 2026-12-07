use std::net::{IpAddr, SocketAddr};

const MAX_ANCESTOR_LEVELS: usize = 15;

#[derive(Clone)]
#[cfg_attr(test, derive(Debug, PartialEq, Eq))]
pub struct ProcessInfo {
    pub pid: u32,
    pub name: String,
    pub exe: String,
}

#[derive(Clone)]
#[cfg_attr(test, derive(Debug))]
pub struct CallerInfo {
    pub label: String,
    pub unknown: bool,
    pub blocked: bool,
}

impl CallerInfo {
    pub fn unknown() -> Self {
        Self {
            label: "unknown".to_string(),
            unknown: true,
            blocked: false,
        }
    }
}

/// Builds caller info from an outermost-first process ancestry chain.
pub fn build_info(chain: &[ProcessInfo]) -> CallerInfo {
    if chain.is_empty() {
        return CallerInfo::unknown();
    }
    let mut blocked = false;
    let mut labels = Vec::with_capacity(chain.len());
    for p in chain {
        if is_herdr_executable(&p.exe, &p.name) {
            blocked = true;
        }
        labels.push(display_name(p));
    }
    CallerInfo {
        label: labels.join(" → "),
        unknown: false,
        blocked,
    }
}

/// Resolves the local process chain owning the peer end of a loopback TCP connection.
pub fn lookup(remote_addr: Option<SocketAddr>, local_port: u16) -> CallerInfo {
    let Some(addr) = remote_addr else {
        return CallerInfo::unknown();
    };
    let peer_ip = unmap_ip(addr.ip());
    let peer_port = addr.port();
    if peer_port == 0 {
        return CallerInfo::unknown();
    }
    lookup_platform(peer_ip, peer_port, local_port)
}

fn unmap_ip(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map(IpAddr::V4).unwrap_or(IpAddr::V6(v6)),
        v4 => v4,
    }
}

fn is_herdr_executable(exe: &str, name: &str) -> bool {
    if !exe.is_empty() && is_herdr_name(base_name(exe)) {
        return true;
    }
    if !name.is_empty() && is_herdr_name(name) {
        return true;
    }
    false
}

fn is_herdr_name(v: &str) -> bool {
    let c = v.trim().to_ascii_lowercase();
    let c = c.strip_suffix(".exe").unwrap_or(&c);
    c == "herdr" || c == "herdr-core"
}

fn display_name(p: &ProcessInfo) -> String {
    if let Some(app) = macos_app_bundle_name(&p.exe) {
        return app;
    }
    let trimmed = p.name.trim();
    if !trimmed.is_empty() {
        return trimmed.to_string();
    }
    if !p.exe.is_empty() {
        return base_name(&p.exe).to_string();
    }
    format!("pid:{}", p.pid)
}

/// Extracts `<Name>.app` when `exe` is the main bundle binary under `<Name>.app/Contents/MacOS/<bin>`.
fn macos_app_bundle_name(exe: &str) -> Option<String> {
    if exe.is_empty() {
        return None;
    }
    const MARKER: &str = ".app/Contents/MacOS/";
    let idx = exe.rfind(MARKER)?;
    let prefix = &exe[..idx + ".app".len()];
    let name = base_name(prefix);
    if name.is_empty() {
        None
    } else {
        Some(name.to_string())
    }
}

fn base_name(p: &str) -> &str {
    let trimmed = p.trim_end_matches(['/', '\\']);
    if trimmed.is_empty() {
        return "";
    }
    match trimmed.rfind(['/', '\\']) {
        Some(i) => &trimmed[i + 1..],
        None => trimmed,
    }
}

// --- macOS implementation (netstat2 + sysinfo) ---

#[cfg(any(target_os = "macos", windows))]
fn lookup_platform(peer_ip: IpAddr, peer_port: u16, local_port: u16) -> CallerInfo {
    use netstat2::{get_sockets_info, AddressFamilyFlags, ProtocolFlags, ProtocolSocketInfo};
    use std::collections::BTreeSet;
    use sysinfo::{Pid, ProcessRefreshKind, ProcessesToUpdate, System, UpdateKind};

    let Ok(sockets) = get_sockets_info(
        AddressFamilyFlags::IPV4 | AddressFamilyFlags::IPV6,
        ProtocolFlags::TCP,
    ) else {
        return CallerInfo::unknown();
    };

    let self_pid = std::process::id();
    let mut peer_pid: u32 = 0;
    for si in sockets {
        if let ProtocolSocketInfo::Tcp(t) = si.protocol_socket_info {
            if t.local_port != peer_port || t.remote_port != local_port {
                continue;
            }
            if unmap_ip(t.local_addr) != peer_ip {
                continue;
            }
            if let Some(&pid) = si
                .associated_pids
                .iter()
                .find(|&&p| p > 0 && p != self_pid)
            {
                peer_pid = pid;
                break;
            }
        }
    }
    if peer_pid == 0 {
        return CallerInfo::unknown();
    }

    let mut sys = System::new();
    sys.refresh_processes_specifics(
        ProcessesToUpdate::All,
        true,
        ProcessRefreshKind::nothing().with_exe(UpdateKind::OnlyIfNotSet),
    );

    let mut rev: Vec<ProcessInfo> = Vec::with_capacity(MAX_ANCESTOR_LEVELS);
    let mut seen: BTreeSet<u32> = BTreeSet::new();
    let mut pid = peer_pid;
    while pid > 1 && rev.len() < MAX_ANCESTOR_LEVELS && seen.insert(pid) {
        let Some(proc_) = sys.process(Pid::from_u32(pid)) else {
            break;
        };
        let name = proc_.name().to_string_lossy().into_owned();
        let exe = proc_
            .exe()
            .map(|p| p.to_string_lossy().into_owned())
            .unwrap_or_default();
        rev.push(ProcessInfo { pid, name, exe });
        match proc_.parent().map(|p| p.as_u32()) {
            Some(ppid) if ppid > 1 && ppid != pid => pid = ppid,
            _ => break,
        }
    }
    rev.reverse();
    build_info(&rev)
}

// --- Linux /proc parsers (compiled on Linux and in unit tests) ---

#[cfg(any(target_os = "linux", test))]
fn parse_proc_hex_ip(hex: &str, is_v6: bool) -> Option<IpAddr> {
    use std::net::{Ipv4Addr, Ipv6Addr};
    if !is_v6 {
        if hex.len() != 8 {
            return None;
        }
        let n = u32::from_str_radix(hex, 16).ok()?;
        return Some(IpAddr::V4(Ipv4Addr::from(n.to_ne_bytes())));
    }
    if hex.len() != 32 {
        return None;
    }
    let mut bytes = [0u8; 16];
    for i in 0..4 {
        let chunk = u32::from_str_radix(&hex[i * 8..(i + 1) * 8], 16).ok()?;
        bytes[i * 4..(i + 1) * 4].copy_from_slice(&chunk.to_ne_bytes());
    }
    Some(unmap_ip(IpAddr::V6(Ipv6Addr::from(bytes))))
}

#[cfg(any(target_os = "linux", test))]
fn parse_proc_net_tcp_inode(
    content: &str,
    peer_ip: IpAddr,
    peer_port: u16,
    server_port: u16,
    is_v6: bool,
) -> Option<u64> {
    let target_ip = unmap_ip(peer_ip);
    for line in content.lines() {
        let mut cols = line.split_whitespace();
        let _sl = cols.next()?;
        let Some(local) = cols.next() else {
            continue;
        };
        let Some(rem) = cols.next() else {
            continue;
        };
        let Some((l_ip_hex, l_port_hex)) = local.split_once(':') else {
            continue;
        };
        let Some((_r_ip_hex, r_port_hex)) = rem.split_once(':') else {
            continue;
        };
        let Ok(l_port) = u16::from_str_radix(l_port_hex, 16) else {
            continue;
        };
        if l_port != peer_port {
            continue;
        }
        let Ok(r_port) = u16::from_str_radix(r_port_hex, 16) else {
            continue;
        };
        if r_port != server_port {
            continue;
        }
        let Some(l_ip) = parse_proc_hex_ip(l_ip_hex, is_v6) else {
            continue;
        };
        if l_ip != target_ip {
            continue;
        }
        // Remaining columns after col 2: st(3), tx/rx(4), tr/tm(5), retrnsmt(6), uid(7), timeout(8), inode(9)
        let inode_str = cols.nth(6)?;
        if let Ok(inode) = inode_str.parse::<u64>() {
            if inode > 0 {
                return Some(inode);
            }
        }
    }
    None
}

#[cfg(any(target_os = "linux", test))]
fn parse_proc_stat(content: &str) -> Option<(String, u32)> {
    let lparen = content.find('(')?;
    let rparen = content.rfind(')')?;
    if rparen <= lparen {
        return None;
    }
    let comm = content[lparen + 1..rparen].to_string();
    let rest = content[rparen + 1..].trim_start();
    let mut fields = rest.split_whitespace();
    let _state = fields.next()?;
    let ppid = fields.next()?.parse::<u32>().ok()?;
    Some((comm, ppid))
}

#[cfg(target_os = "linux")]
fn lookup_platform(peer_ip: IpAddr, peer_port: u16, local_port: u16) -> CallerInfo {
    use std::collections::BTreeSet;
    use std::fs;
    use std::path::Path;

    let mut inode = None;
    if let Ok(raw) = fs::read_to_string("/proc/net/tcp") {
        inode = parse_proc_net_tcp_inode(&raw, peer_ip, peer_port, local_port, false);
    }
    if inode.is_none() {
        if let Ok(raw) = fs::read_to_string("/proc/net/tcp6") {
            inode = parse_proc_net_tcp_inode(&raw, peer_ip, peer_port, local_port, true);
        }
    }
    let Some(inode) = inode else {
        return CallerInfo::unknown();
    };

    let self_pid = std::process::id();
    let needle = format!("socket:[{inode}]");
    let mut peer_pid: u32 = 0;
    if let Ok(proc_entries) = fs::read_dir("/proc") {
        'outer: for entry in proc_entries.flatten() {
            let fname = entry.file_name();
            let Some(pid) = fname.to_str().and_then(|s| s.parse::<u32>().ok()) else {
                continue;
            };
            if pid == 0 || pid == self_pid {
                continue;
            }
            let fd_dir = entry.path().join("fd");
            let Ok(fds) = fs::read_dir(fd_dir) else {
                continue;
            };
            for fd in fds.flatten() {
                if let Ok(target) = fs::read_link(fd.path()) {
                    if target.to_str() == Some(needle.as_str()) {
                        peer_pid = pid;
                        break 'outer;
                    }
                }
            }
        }
    }
    if peer_pid == 0 {
        return CallerInfo::unknown();
    }

    let mut rev: Vec<ProcessInfo> = Vec::with_capacity(MAX_ANCESTOR_LEVELS);
    let mut seen: BTreeSet<u32> = BTreeSet::new();
    let mut pid = peer_pid;
    while pid > 1 && rev.len() < MAX_ANCESTOR_LEVELS && seen.insert(pid) {
        let stat_path = format!("/proc/{pid}/stat");
        let Ok(stat_raw) = fs::read_to_string(&stat_path) else {
            break;
        };
        let Some((comm, ppid)) = parse_proc_stat(&stat_raw) else {
            break;
        };
        let exe_path = format!("/proc/{pid}/exe");
        let exe = fs::read_link(Path::new(&exe_path))
            .ok()
            .map(|p| {
                let s = p.to_string_lossy().into_owned();
                s.strip_suffix(" (deleted)").unwrap_or(&s).to_string()
            })
            .unwrap_or_default();
        rev.push(ProcessInfo {
            pid,
            name: comm,
            exe,
        });
        if ppid <= 1 || ppid == pid {
            break;
        }
        pid = ppid;
    }
    rev.reverse();
    build_info(&rev)
}

#[cfg(not(any(target_os = "macos", target_os = "linux", windows)))]
fn lookup_platform(_peer_ip: IpAddr, _peer_port: u16, _local_port: u16) -> CallerInfo {
    CallerInfo::unknown()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::{Ipv4Addr, Ipv6Addr};

    #[test]
    fn build_info_labels_and_herdr_blocking() {
        let chain = vec![
            ProcessInfo {
                pid: 100,
                name: "Claude".into(),
                exe: "/Applications/Claude.app/Contents/MacOS/Claude".into(),
            },
            ProcessInfo {
                pid: 200,
                name: "node".into(),
                exe: "/opt/homebrew/bin/node".into(),
            },
        ];
        let info = build_info(&chain);
        assert!(!info.unknown);
        assert!(!info.blocked);
        assert_eq!(info.label, "Claude.app → node");

        let blocked_chain = vec![
            ProcessInfo {
                pid: 50,
                name: "herdr-core".into(),
                exe: "/Applications/Herdr.app/Contents/MacOS/herdr-core".into(),
            },
            ProcessInfo {
                pid: 51,
                name: "zsh".into(),
                exe: "/bin/zsh".into(),
            },
            ProcessInfo {
                pid: 52,
                name: "curl".into(),
                exe: "/usr/bin/curl".into(),
            },
        ];
        let binfo = build_info(&blocked_chain);
        assert!(binfo.blocked);
        assert_eq!(binfo.label, "Herdr.app → zsh → curl");

        let herdr_cli = build_info(&[ProcessInfo {
            pid: 99,
            name: "herdr".into(),
            exe: "/Users/dev/.local/bin/herdr".into(),
        }]);
        assert!(herdr_cli.blocked);
    }

    #[test]
    fn proc_net_tcp_and_stat_fixture_parsing() {
        // 127.0.0.1:54321 (0xD431) -> 127.0.0.1:47615 (0xB9FF), inode 987654
        let tcp_fixture = "\
  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:B9FF 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 111111 1 00000000 100 0 0 10 0
   1: 0100007F:D431 0100007F:B9FF 01 00000000:00000000 00:00000000 00000000  1000        0 987654 1 00000000 20 4 30 10 -1
";
        assert_eq!(
            parse_proc_net_tcp_inode(
                tcp_fixture,
                IpAddr::V4(Ipv4Addr::LOCALHOST),
                54321,
                47615,
                false
            ),
            Some(987654)
        );
        assert_eq!(
            parse_proc_net_tcp_inode(
                tcp_fixture,
                IpAddr::V4(Ipv4Addr::LOCALHOST),
                54322,
                47615,
                false
            ),
            None
        );

        // ::1:54321 -> ::1:47615 (inode 222222) and ::ffff:127.0.0.1:54322 -> ::ffff:127.0.0.1:47615 (inode 333333)
        let tcp6_fixture = "\
  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:D431 00000000000000000000000001000000:B9FF 01 00000000:00000000 00:00000000 00000000  1000        0 222222 1 00000000
   1: 0000000000000000FFFF00000100007F:D432 0000000000000000FFFF00000100007F:B9FF 01 00000000:00000000 00:00000000 00000000  1000        0 333333 1 00000000
";
        assert_eq!(
            parse_proc_net_tcp_inode(
                tcp6_fixture,
                IpAddr::V6(Ipv6Addr::LOCALHOST),
                54321,
                47615,
                true
            ),
            Some(222222)
        );
        assert_eq!(
            parse_proc_net_tcp_inode(
                tcp6_fixture,
                IpAddr::V4(Ipv4Addr::LOCALHOST),
                54322,
                47615,
                true
            ),
            Some(333333)
        );

        // /proc/<pid>/stat with spaces and nested parens in comm
        assert_eq!(
            parse_proc_stat("4321 (Web Content (1)) S 1234 1234 1000 0 -1 4194304"),
            Some(("Web Content (1)".to_string(), 1234))
        );
        assert_eq!(
            parse_proc_stat("900 (herdr-core) S 1 900 900 0 -1"),
            Some(("herdr-core".to_string(), 1))
        );
    }
}
