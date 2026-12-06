/// Single version string sourced from the repository VERSION file,
/// optionally overridden at compile time via HUDDLE_VERSION.
pub fn version() -> &'static str {
    match option_env!("HUDDLE_VERSION") {
        Some(v) if !v.is_empty() => v,
        _ => include_str!("../VERSION").trim(),
    }
}
