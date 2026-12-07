use std::ffi::OsString;
use std::fs;
use std::os::windows::ffi::OsStringExt;
use std::path::Path;
use windows::core::{Interface, Result, HSTRING};
use windows::Win32::Foundation::RPC_E_CHANGED_MODE;
use windows::Win32::System::Com::{
    CoCreateInstance, CoInitializeEx, CoUninitialize, IPersistFile, CLSCTX_INPROC_SERVER,
    COINIT_APARTMENTTHREADED, STGM_READ,
};
use windows::Win32::UI::Shell::{IShellLinkW, ShellLink};

fn with_link<T>(f: impl FnOnce(IShellLinkW, IPersistFile) -> Result<T>) -> Result<T> {
    let init = unsafe { CoInitializeEx(None, COINIT_APARTMENTTHREADED) };
    // An existing COM apartment on this thread also supports ShellLink.
    if init != RPC_E_CHANGED_MODE {
        init.ok()?;
    }
    let result = (|| {
        let link: IShellLinkW =
            unsafe { CoCreateInstance(&ShellLink, None, CLSCTX_INPROC_SERVER)? };
        let file = link.cast()?;
        f(link, file)
    })();
    if init.is_ok() {
        unsafe { CoUninitialize() };
    }
    result
}

pub(super) fn matches(path: &Path, target: &Path) -> bool {
    if !target.is_file() || !path.is_file() {
        return false;
    }
    with_link(|link, file| unsafe {
        file.Load(&HSTRING::from(path.as_os_str()), STGM_READ)?;
        let mut buf = vec![0u16; 32768];
        link.GetPath(&mut buf, std::ptr::null_mut(), 0)?;
        let len = buf.iter().position(|&c| c == 0).unwrap_or(buf.len());
        let saved = OsString::from_wide(&buf[..len]);
        link.GetArguments(&mut buf)?;
        Ok(buf[0] == 0 && crate::setup::same_place(Path::new(&saved), target))
    })
    .unwrap_or(false)
}

pub(super) fn install(path: &Path, target: &Path) -> std::result::Result<(), String> {
    if !target.is_file() {
        return Err(format!("missing sign-in launcher {}", target.display()));
    }
    // Publish only a fully written shortcut, including during repair or upgrade.
    let temp = path.with_extension(format!("{}.part", crate::util::random_hex(8)));
    let result = with_link(|link, file| unsafe {
        link.SetPath(&HSTRING::from(target.as_os_str()))?;
        file.Save(&HSTRING::from(temp.as_os_str()), false)
    })
    .map_err(|e| format!("create sign-in shortcut: {e}"))
    .and_then(|()| fs::rename(&temp, path).map_err(|e| format!("install {}: {e}", path.display())));
    if result.is_err() {
        let _ = fs::remove_file(temp);
    }
    result
}
