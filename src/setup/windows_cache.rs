use std::fs;
use std::io;
use std::os::windows::fs::MetadataExt;
use std::path::{Path, PathBuf};

fn plain(path: &Path, directory: bool) -> bool {
    use windows_sys::Win32::Storage::FileSystem::FILE_ATTRIBUTE_REPARSE_POINT;
    fs::symlink_metadata(path).is_ok_and(|m| {
        m.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT == 0
            && if directory { m.is_dir() } else { m.is_file() }
    })
}

fn cached_binary(dir: &Path) -> bool {
    dir.file_name()
        .and_then(|s| s.to_str())
        .is_some_and(|s| s.len() == 64 && s.bytes().all(|b| b.is_ascii_hexdigit()))
        && plain(dir, true)
        && plain(&dir.join("huddle.exe"), false)
}

fn versions(cache: &Path) -> io::Result<Vec<PathBuf>> {
    if !cache.parent().is_some_and(|p| plain(p, true)) || !plain(cache, true) {
        return Ok(Vec::new());
    }
    let mut files = Vec::new();
    for entry in fs::read_dir(cache)? {
        let dir = entry?.path();
        if cached_binary(&dir) {
            files.push(dir);
        }
    }
    Ok(files)
}

pub fn plan(cache: PathBuf, result: &mut super::PlanResult) {
    if versions(&cache).map_or(true, |dirs| !dirs.is_empty()) {
        result.push(
            format!(
                "remove unpacked huddle executables from {}",
                cache.display()
            ),
            super::StepAction::CleanCache(cache),
        );
    }
}

fn remove_if_empty(dir: &Path) -> io::Result<()> {
    match fs::remove_dir(dir) {
        Err(e)
            if matches!(
                e.kind(),
                io::ErrorKind::DirectoryNotEmpty | io::ErrorKind::NotFound
            ) =>
        {
            Ok(())
        }
        result => result,
    }
}

pub fn clean(cache: &Path) -> io::Result<()> {
    let dirs = versions(cache)?;
    if dirs.is_empty() {
        return Ok(());
    }
    let exe = std::env::current_exe()?.canonicalize()?;
    for dir in dirs {
        let bin = dir.join("huddle.exe");
        if bin.canonicalize()? == exe {
            self_replace::self_delete_outside_path(cache)?;
        } else {
            fs::remove_file(bin)?;
        }
        let gui = dir.join("huddle-startup.exe");
        if plain(&gui, false) {
            fs::remove_file(gui)?;
        }
        remove_if_empty(&dir)?;
    }
    remove_if_empty(cache)
}
