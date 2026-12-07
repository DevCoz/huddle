use std::ffi::OsStr;
use std::io::{self, ErrorKind};
use std::os::windows::ffi::{OsStrExt, OsStringExt};
use std::path::Path;
use windows_sys::Win32::System::Environment::ExpandEnvironmentStringsW;
use windows_sys::Win32::UI::WindowsAndMessaging::{
    SendMessageTimeoutW, HWND_BROADCAST, SMTO_ABORTIFHUNG, WM_SETTINGCHANGE,
};
use winreg::enums::{REG_EXPAND_SZ, REG_SZ};
use winreg::transaction::Transaction;
use winreg::types::{FromRegValue, ToRegValue};
use winreg::{RegKey, RegValue, HKCU};

const OWNER_KEY: &str = r"Software\Huddle\Installer";

fn optional<T>(r: io::Result<T>) -> io::Result<Option<T>> {
    match r {
        Ok(v) => Ok(Some(v)),
        Err(e) if e.kind() == ErrorKind::NotFound => Ok(None),
        Err(e) => Err(e),
    }
}

fn text(raw: &RegValue) -> io::Result<String> {
    if !matches!(raw.vtype, REG_SZ | REG_EXPAND_SZ) || raw.bytes.len() % 2 != 0 {
        return Err(io::Error::new(
            ErrorKind::InvalidData,
            "invalid registry Path type or length",
        ));
    }
    let s = std::ffi::OsString::from_reg_value(raw)?
        .into_string()
        .map_err(|_| io::Error::new(ErrorKind::InvalidData, "invalid UTF-16 in Path"))?;
    if s.contains('\0') {
        return Err(io::Error::new(
            ErrorKind::InvalidData,
            "embedded NUL in Path",
        ));
    }
    Ok(s)
}

fn expand(entry: &OsStr) -> std::ffi::OsString {
    let src: Vec<_> = entry.encode_wide().chain(Some(0)).collect();
    let n = unsafe { ExpandEnvironmentStringsW(src.as_ptr(), std::ptr::null_mut(), 0) };
    let mut buf = vec![0; n as usize];
    if n > 0 && unsafe { ExpandEnvironmentStringsW(src.as_ptr(), buf.as_mut_ptr(), n) } == n {
        std::ffi::OsString::from_wide(&buf[..buf.len() - 1])
    } else {
        entry.to_owned()
    }
}

fn contains(raw: Option<&RegValue>, dir: &Path) -> io::Result<bool> {
    let Some(raw) = raw else { return Ok(false) };
    Ok(std::env::split_paths(&text(raw)?).any(|entry| {
        let path = if raw.vtype == REG_EXPAND_SZ {
            std::path::PathBuf::from(expand(entry.as_os_str()))
        } else {
            entry
        };
        path.as_os_str().eq_ignore_ascii_case(dir.as_os_str()) || super::same_place(&path, dir)
    }))
}

pub fn installed(dir: &Path) -> io::Result<bool> {
    let Some(key) = optional(HKCU.open_subkey("Environment"))? else {
        return Ok(false);
    };
    contains(optional(key.get_raw_value("Path"))?.as_ref(), dir)
}

fn owns(root: &RegKey, dir: &Path) -> io::Result<bool> {
    let Some(key) = optional(root.open_subkey(OWNER_KEY))? else {
        return Ok(false);
    };
    Ok(optional(key.get_value::<String, _>("AddedPath"))?.as_deref() == dir.to_str())
}

pub fn owned(dir: &Path) -> io::Result<bool> {
    owns(&HKCU, dir)
}

// Commit the ownership marker and Path together. A failed or competing edit
// must never leave an entry that the installer cannot distinguish from the user's.
fn update(root: &RegKey, dir: &Path, add: bool) -> io::Result<bool> {
    let entry = std::env::join_paths([dir]).map_err(io::Error::other)?;
    let entry = entry
        .to_str()
        .ok_or_else(|| io::Error::other("invalid install path"))?;
    let tx = Transaction::new()?;
    let (key, _) = root.create_subkey_transacted("Environment", &tx)?;
    let raw = optional(key.get_raw_value("Path"))?;
    let original = raw.as_ref().map(text).transpose()?.unwrap_or_default();
    let (owner, _) = root.create_subkey_transacted(OWNER_KEY, &tx)?;
    let mut updated = original.clone();
    let mut delete_value = false;
    if add {
        if contains(raw.as_ref(), dir)? {
            return Ok(false);
        }
        if !updated.is_empty() {
            updated.push(';');
        }
        updated.push_str(entry);
        owner.set_value("AddedPath", &dir.as_os_str())?;
        owner.set_value("CreatedPath", &u32::from(raw.is_none()))?;
    } else {
        if optional(owner.get_value::<String, _>("AddedPath"))?.as_deref() != dir.to_str() {
            return Ok(false);
        }
        // Match only the literal entry we wrote, preserving unrelated quoting,
        // separators, environment references and any edits made after install.
        let mut quoted = false;
        let mut entries: Vec<_> = original
            .split(|c| {
                if c == '"' {
                    quoted = !quoted;
                }
                c == ';' && !quoted
            })
            .collect();
        if let Some(index) = entries.iter().rposition(|s| *s == entry) {
            entries.remove(index);
            updated = entries.join(";");
            delete_value = updated.is_empty() && owner.get_value::<u32, _>("CreatedPath")? == 1;
        }
        owner.delete_value("AddedPath")?;
        owner.delete_value("CreatedPath")?;
    }
    let changed = updated != original;
    if delete_value {
        key.delete_value("Path")?;
    } else if changed {
        let mut value = updated.to_reg_value();
        value.vtype = raw.map_or(REG_EXPAND_SZ, |v| v.vtype);
        key.set_raw_value("Path", &value)?;
    }
    tx.commit()?;
    Ok(changed)
}

pub fn apply(dir: &Path, add: bool) -> Result<(), String> {
    if update(&HKCU, dir, add).map_err(|e| format!("update Windows user Path: {e}"))? {
        let environment: Vec<_> = "Environment".encode_utf16().chain(Some(0)).collect();
        unsafe {
            SendMessageTimeoutW(
                HWND_BROADCAST,
                WM_SETTINGCHANGE,
                0,
                environment.as_ptr() as isize,
                SMTO_ABORTIFHUNG,
                1000,
                std::ptr::null_mut(),
            );
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn user_path_round_trip() {
        // All reads and writes use a private registry subtree, including ownership.
        let subkey = format!(r"Software\HuddlePathTest-{}", crate::util::random_hex(8));
        let (root, _) = HKCU.create_subkey(&subkey).unwrap();
        struct Cleanup(String);
        impl Drop for Cleanup {
            fn drop(&mut self) {
                let _ = HKCU.delete_subkey_all(&self.0);
            }
        }
        let _cleanup = Cleanup(subkey);
        let (env, _) = root.create_subkey("Environment").unwrap();
        let dir = Path::new(r"C:\My Apps;Tools\huddle");
        let original = r#"%SystemRoot%\system32;"C:\my;tools";"#;
        for kind in [REG_SZ, REG_EXPAND_SZ] {
            let mut raw = original.to_reg_value();
            raw.vtype = kind.clone();
            env.set_raw_value("Path", &raw).unwrap();
            assert!(update(&root, dir, true).unwrap());
            assert!(!update(&root, dir, true).unwrap());
            raw = env.get_raw_value("Path").unwrap();
            assert_eq!(raw.vtype, kind);
            let edited = format!("{};later", text(&raw).unwrap());
            let mut raw = edited.to_reg_value();
            raw.vtype = kind.clone();
            env.set_raw_value("Path", &raw).unwrap();
            assert!(update(&root, dir, false).unwrap());
            assert_eq!(
                env.get_value::<String, _>("Path").unwrap(),
                format!("{original};later")
            );
            assert_eq!(env.get_raw_value("Path").unwrap().vtype, kind);
            assert!(!owns(&root, dir).unwrap());
        }
        env.delete_value("Path").unwrap();
        assert!(update(&root, dir, true).unwrap());
        assert!(update(&root, dir, false).unwrap());
        assert!(optional(env.get_raw_value("Path")).unwrap().is_none());

        let mut raw = r"%SystemRoot%\System32".to_reg_value();
        raw.vtype = REG_EXPAND_SZ;
        env.set_raw_value("Path", &raw).unwrap();
        let system =
            std::path::PathBuf::from(std::env::var_os("SystemRoot").unwrap()).join("system32");
        assert!(!update(&root, &system, true).unwrap());
        assert!(!owns(&root, &system).unwrap());
        assert!(!update(&root, &system, false).unwrap());
        assert_eq!(env.get_raw_value("Path").unwrap().bytes, raw.bytes);
    }
}
