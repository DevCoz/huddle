#![cfg_attr(windows, windows_subsystem = "windows")]

#[cfg(windows)]
fn main() -> std::process::ExitCode {
    use std::os::windows::process::CommandExt;
    use std::process::{Command, ExitCode, Stdio};
    use windows_sys::Win32::System::Threading::CREATE_NO_WINDOW;

    let Ok(launcher) = std::env::current_exe() else {
        return ExitCode::FAILURE;
    };
    let exe = launcher.with_file_name("huddle.exe");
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
