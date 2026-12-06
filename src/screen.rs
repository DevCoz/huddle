/// Reports whether an ANSI-formatted visible screen (from `herdr pane read
/// --source visible --format ansi`) shows an empty CLI input box with no dialog
/// footer below. Port of `internal/adapters/adapters.go` `InputEmpty` without regex.
pub fn input_empty(screen_ansi: &str) -> bool {
    let mut rows: Vec<&str> = Vec::new();
    for raw_line in screen_ansi.split('\n') {
        let line = raw_line.strip_suffix('\r').unwrap_or(raw_line);
        if !strip_sgr(line).trim().is_empty() {
            rows.push(line);
        }
    }
    let start = rows.len().saturating_sub(20);
    let tail = &rows[start..];

    for i in (0..tail.len()).rev() {
        let plain = strip_sgr(tail[i]);
        if is_prompt_line(&plain) {
            let mut below = String::new();
            for row in &tail[i + 1..] {
                if !below.is_empty() {
                    below.push(' ');
                }
                below.push_str(&strip_sgr(row));
            }
            let typed = typed_text(tail[i]);
            let trimmed =
                typed.trim_matches([' ', '\u{00a0}', '│', '┃', '❯', '›', '»', '>']);
            return trimmed.is_empty() && !has_dialog_footer(&below);
        }
    }
    false
}

fn is_prompt_line(plain: &str) -> bool {
    let rest = plain.trim_start_matches([' ', '\t', '\r', '\n', '\x0c', '\x0b', '│', '┃']);
    let mut chars = rest.chars();
    let Some(first) = chars.next() else {
        return false;
    };
    if !matches!(first, '❯' | '›' | '»' | '>') {
        return false;
    }
    match chars.next() {
        None => true,
        Some(c) => c.is_whitespace() || c == '\u{00a0}',
    }
}

fn has_dialog_footer(below: &str) -> bool {
    let lc = below.to_ascii_lowercase();
    lc.contains("esc to cancel")
        || lc.contains("enter to select")
        || lc.contains("enter to confirm")
        || lc.contains("to navigate")
}

/// Strips SGR escape sequences `\x1b[([0-9;:]*)m` from `s`.
pub fn strip_sgr(s: &str) -> String {
    let bytes = s.as_bytes();
    let mut out = String::with_capacity(s.len());
    let mut i = 0;
    while i < bytes.len() {
        if let Some((end, _)) = match_sgr(bytes, i) {
            i = end;
        } else {
            let ch = s[i..].chars().next().unwrap();
            out.push(ch);
            i += ch.len_utf8();
        }
    }
    out
}

/// Strips dim (SGR 2) and grey (SGR 90 or 38;5;8) placeholder spans from an ANSI line.
fn typed_text(row: &str) -> String {
    let bytes = row.as_bytes();
    let mut out = String::with_capacity(row.len());
    let mut dim = false;
    let mut grey = false;
    let mut i = 0;

    while i < bytes.len() {
        if let Some((end, param)) = match_sgr(bytes, i) {
            if param.is_empty() {
                dim = false;
                grey = false;
            } else {
                let codes: Vec<&str> = param.split([':', ';']).collect();
                let mut idx = 0;
                while idx < codes.len() {
                    match codes[idx] {
                        "0" | "" => {
                            dim = false;
                            grey = false;
                        }
                        "2" => dim = true,
                        "22" => dim = false,
                        "38" => {
                            if idx + 2 < codes.len() && codes[idx + 1] == "5" {
                                grey = codes[idx + 2] == "8";
                                idx += 2;
                            } else {
                                grey = false;
                                idx += 4;
                            }
                        }
                        "48" => {
                            if idx + 1 < codes.len() && codes[idx + 1] == "5" {
                                idx += 2;
                            } else {
                                idx += 4;
                            }
                        }
                        code => {
                            if let Ok(n) = code.parse::<u32>() {
                                if (30..=39).contains(&n) || (90..=97).contains(&n) {
                                    grey = n == 90;
                                }
                            }
                        }
                    }
                    idx += 1;
                }
            }
            i = end;
        } else {
            let ch = row[i..].chars().next().unwrap();
            if !(dim || grey) {
                out.push(ch);
            }
            i += ch.len_utf8();
        }
    }
    out
}

/// Matches `\x1b[([0-9;:]*)m` at byte index `start`. Returns `(end_index, param_str)`.
fn match_sgr(bytes: &[u8], start: usize) -> Option<(usize, &str)> {
    if start + 2 >= bytes.len() || bytes[start] != 0x1b || bytes[start + 1] != b'[' {
        return None;
    }
    let mut j = start + 2;
    while j < bytes.len() {
        let b = bytes[j];
        if b == b'm' {
            let param = std::str::from_utf8(&bytes[start + 2..j]).ok()?;
            return Some((j + 1, param));
        }
        if !(b.is_ascii_digit() || b == b';' || b == b':') {
            return None;
        }
        j += 1;
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn input_empty_matches_go_cases_including_codex_guillemet() {
        assert!(input_empty("output\n❯ \x1b[2mTry asking something\x1b[0m\n"));
        assert!(input_empty("output\n› \x1b[90mAsk Codex to do anything\x1b[0m\n"));

        // Codex 0.172 truecolor » prompt with dim placeholder and status lines below.
        let codex_alt = concat!(
            "output\n",
            "\x1b[0m\x1b[1m\x1b[38;2;195;147;255m\x1b[48;2;65;69;76m»\x1b[0m",
            "\x1b[48;2;65;69;76m \x1b[0m\x1b[2m\x1b[48;2;65;69;76mAsk Codex to do anything\x1b[0m",
            "\x1b[48;2;65;69;76m          \x1b[0m\n",
            "\n  GPT-6.2-Astra ultra · ~/project · Main [default]\n",
            "  ← for agents · ? for shortcuts                ⚠ 6 warnings · f2 to view\n"
        );
        assert!(input_empty(codex_alt));

        assert!(!input_empty("output\n» a draft in Codex\n"));
        assert!(!input_empty("output\n❯ draft text user is typing\n"));
        assert!(!input_empty(
            "Question?\n❯ 1. Option A\n  2. Option B\nEnter to select · Esc to cancel\n"
        ));
        assert!(!input_empty(
            "long screen with no prompt symbol\njust output lines\n"
        ));
    }
}
