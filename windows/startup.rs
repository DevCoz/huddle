#![cfg_attr(windows, windows_subsystem = "windows")]

#[cfg(windows)]
fn main() -> std::process::ExitCode {
    use std::os::windows::process::CommandExt;
    use std::process::{Command, ExitCode, Stdio};
    use windows_sys::Win32::System::Threading::CREATE_NO_WINDOW;

    let Some(home) = std::env::var_os("USERPROFILE") else {
        return ExitCode::FAILURE;
    };
    let exe =
        std::path::PathBuf::from(home).join(".agents/skills/huddle/bin/windows-amd64/huddle.exe");
    match Command::new(exe)
        .arg("status")
        .creation_flags(CREATE_NO_WINDOW)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
    {
        Ok(s) if s.success() => ExitCode::SUCCESS,
        _ => ExitCode::FAILURE,
    }
}

#[cfg(not(windows))]
fn main() {}
