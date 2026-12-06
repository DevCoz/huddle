/// Targeted line-based TOML reader/editor for `~/.codex/config.toml`.
/// No TOML parser crate is used; comments, formatting, and unrelated tables
/// are preserved verbatim.

pub fn format_toml_string(s: &str) -> String {
    let mut out = String::with_capacity(s.len() + 2);
    out.push('"');
    for ch in s.chars() {
        match ch {
            '\\' => out.push_str("\\\\"),
            '"' => out.push_str("\\\""),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

fn parse_table_header(line: &str) -> Option<&str> {
    let s = line.trim_start_matches([' ', '\t']);
    let rest = s.strip_prefix('[')?;
    if rest.starts_with('[') {
        return None;
    }
    let close = rest.find(']')?;
    let name = &rest[..close];
    if name.contains('[') || name.contains(']') {
        return None;
    }
    let after = rest[close + 1..].trim_start_matches([' ', '\t']);
    if !after.is_empty() && !after.starts_with('#') {
        return None;
    }
    Some(name.trim())
}

fn split_key_value(line: &str) -> Option<(&str, &str)> {
    let s = line.trim_start_matches([' ', '\t']);
    if s.is_empty() || s.starts_with('#') || s.starts_with('[') {
        return None;
    }
    let (k, v) = s.split_once('=')?;
    Some((k.trim(), v.trim()))
}

fn strip_inline_comment(val: &str) -> &str {
    let bytes = val.as_bytes();
    let mut in_double = false;
    let mut in_single = false;
    let mut escape = false;
    for (i, &b) in bytes.iter().enumerate() {
        if in_double {
            if escape {
                escape = false;
            } else if b == b'\\' {
                escape = true;
            } else if b == b'"' {
                in_double = false;
            }
        } else if in_single {
            if b == b'\'' {
                in_single = false;
            }
        } else {
            match b {
                b'"' => in_double = true,
                b'\'' => in_single = true,
                b'#' => return val[..i].trim(),
                _ => {}
            }
        }
    }
    val.trim()
}

fn read_raw_value(text: &str, table: &str, key: &str) -> Option<String> {
    let want_table = table.trim();
    let dotted = format!("{want_table}.{key}");
    let mut cur_table = "";
    let mut found: Option<String> = None;

    for raw_line in text.lines() {
        let line = raw_line.trim_end_matches('\r');
        if let Some(hdr) = parse_table_header(line) {
            cur_table = hdr;
            continue;
        }
        if let Some((k, v)) = split_key_value(line) {
            if (cur_table == want_table && k == key) || (cur_table.is_empty() && k == dotted) {
                found = Some(strip_inline_comment(v).to_string());
            }
        }
    }
    found
}

pub fn read_toml_string(text: &str, table: &str, key: &str) -> Option<String> {
    let raw = read_raw_value(text, table, key)?;
    if let Some(inner) = raw.strip_prefix('\'').and_then(|s| s.strip_suffix('\'')) {
        return Some(inner.to_string());
    }
    let inner = raw.strip_prefix('"')?.strip_suffix('"')?;
    let mut out = String::with_capacity(inner.len());
    let mut chars = inner.chars();
    while let Some(c) = chars.next() {
        if c == '\\' {
            match chars.next()? {
                '\\' => out.push('\\'),
                '"' => out.push('"'),
                'n' => out.push('\n'),
                'r' => out.push('\r'),
                't' => out.push('\t'),
                other => {
                    out.push('\\');
                    out.push(other);
                }
            }
        } else {
            out.push(c);
        }
    }
    Some(out)
}

pub fn read_toml_bool(text: &str, table: &str, key: &str) -> Option<bool> {
    match read_raw_value(text, table, key)?.as_str() {
        "true" => Some(true),
        "false" => Some(false),
        _ => None,
    }
}

fn split_lines_keep_empty(s: &str) -> Vec<&str> {
    let trimmed = s.strip_suffix('\n').unwrap_or(s);
    if trimmed.is_empty() {
        return Vec::new();
    }
    trimmed.split('\n').collect()
}

fn find_table_range(lines: &[&str], table: &str) -> Option<(usize, usize)> {
    let want = table.trim();
    let mut start: Option<usize> = None;
    for (i, &ln) in lines.iter().enumerate() {
        let Some(name) = parse_table_header(ln) else {
            continue;
        };
        match start {
            None => {
                if name == want {
                    start = Some(i);
                }
            }
            Some(s) => return Some((s, i)),
        }
    }
    start.map(|s| (s, lines.len()))
}

fn line_matches_key(line: &str, key: &str) -> bool {
    split_key_value(line).is_some_and(|(k, _)| k == key)
}

pub fn set_toml_key(text: &str, table: &str, key: &str, formatted_value: &str) -> String {
    let crlf = text.contains("\r\n");
    let norm = text.replace("\r\n", "\n");
    let lines = split_lines_keep_empty(&norm);
    let assignment = format!("{key} = {formatted_value}");
    let mut out: Vec<String> = Vec::with_capacity(lines.len() + 3);

    if let Some((start, end)) = find_table_range(&lines, table) {
        let mut replaced = false;
        for &ln in &lines[..=start] {
            out.push(ln.to_string());
        }
        for &ln in &lines[start + 1..end] {
            if !replaced && line_matches_key(ln, key) {
                out.push(assignment.clone());
                replaced = true;
            } else {
                out.push(ln.to_string());
            }
        }
        if !replaced {
            let mut insert_at = out.len();
            while insert_at > start + 1 && out[insert_at - 1].trim().is_empty() {
                insert_at -= 1;
            }
            out.insert(insert_at, assignment);
        }
        for &ln in &lines[end..] {
            out.push(ln.to_string());
        }
    } else {
        let trimmed = norm.trim_end_matches('\n');
        if !trimmed.is_empty() {
            for ln in trimmed.split('\n') {
                out.push(ln.to_string());
            }
            out.push(String::new());
        }
        out.push(format!("[{table}]"));
        out.push(assignment);
    }

    let mut res = out.join("\n");
    if !res.ends_with('\n') {
        res.push('\n');
    }
    if crlf {
        res = res.replace('\n', "\r\n");
    }
    res
}

pub fn remove_toml_table(text: &str, table: &str) -> (String, bool) {
    let crlf = text.contains("\r\n");
    let norm = text.replace("\r\n", "\n");
    let lines = split_lines_keep_empty(&norm);

    let Some((start, end)) = find_table_range(&lines, table) else {
        return (text.to_string(), false);
    };

    let mut cut_start = start;
    if cut_start > 0
        && lines[cut_start - 1].trim().is_empty()
        && (end >= lines.len() || lines[end].trim().is_empty())
    {
        cut_start -= 1;
    }

    let mut out: Vec<&str> = Vec::with_capacity(lines.len().saturating_sub(end - cut_start));
    out.extend_from_slice(&lines[..cut_start]);
    out.extend_from_slice(&lines[end..]);

    let joined = out.join("\n");
    let mut res = joined.trim_end_matches('\n').to_string();
    if !res.is_empty() {
        res.push('\n');
    }
    if crlf {
        res = res.replace('\n', "\r\n");
    }
    (res, true)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn toml_edit_preserves_other_servers_and_comments() {
        let orig = "# Codex config\nmodel = \"gpt-5\"\n\n[features]\n# keep my comment\nsomething_else = true\ndaemon_auto_start = true\n\n[mcp_servers.other]\nurl = \"http://127.0.0.1:9999/mcp\"\n";

        let step1 = set_toml_key(orig, "features", "daemon_auto_start", "false");
        assert!(step1.contains("# keep my comment"));
        assert_eq!(read_toml_bool(&step1, "features", "daemon_auto_start"), Some(false));
        assert_eq!(read_toml_bool(&step1, "features", "something_else"), Some(true));

        let url1 = "http://127.0.0.1:47615/mcp/secret-token-123";
        let step2 = set_toml_key(&step1, "mcp_servers.huddle", "url", &format_toml_string(url1));
        assert_eq!(read_toml_string(&step2, "mcp_servers.huddle", "url").as_deref(), Some(url1));
        assert_eq!(
            read_toml_string(&step2, "mcp_servers.other", "url").as_deref(),
            Some("http://127.0.0.1:9999/mcp")
        );

        let url2 = "http://127.0.0.1:47615/mcp/rotated-token";
        let step3 = set_toml_key(&step2, "mcp_servers.huddle", "url", &format_toml_string(url2));
        assert_eq!(step3.matches("[mcp_servers.huddle]").count(), 1);
        assert_eq!(read_toml_string(&step3, "mcp_servers.huddle", "url").as_deref(), Some(url2));

        let (step4, removed) = remove_toml_table(&step3, "mcp_servers.huddle");
        assert!(removed);
        assert_eq!(read_toml_string(&step4, "mcp_servers.huddle", "url"), None);
        assert_eq!(
            read_toml_string(&step4, "mcp_servers.other", "url").as_deref(),
            Some("http://127.0.0.1:9999/mcp")
        );
        assert_eq!(read_toml_bool(&step4, "features", "daemon_auto_start"), Some(false));
    }
}
