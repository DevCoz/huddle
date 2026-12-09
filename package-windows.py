"""Build the Windows x64 skill zip with Python 3.11+ and the Rust MSVC toolchain."""

import os
from pathlib import Path
import subprocess
import tempfile
import tomllib
import zipfile


def main():
    root = Path(__file__).resolve().parent
    skill = root / "huddle"
    version = (root / "VERSION").read_text().strip()
    for path, key in [(root / "Cargo.toml", "package"), (skill / "herdr-plugin.toml", None)]:
        manifest = tomllib.loads(path.read_text(encoding="utf-8"))
        if (manifest[key] if key else manifest)["version"] != version:
            raise SystemExit(f"{path.name} does not match VERSION ({version})")

    target = "x86_64-pc-windows-msvc"
    subprocess.run(
        ["cargo", "build", "--release", "--locked", "--target", target, "--features", "windows-startup"],
        cwd=root, check=True,
    )
    target_dir = root / os.environ.get("CARGO_TARGET_DIR", "target")
    binary = target_dir / target / "release" / "huddle.exe"
    dist = root / "dist"
    dist.mkdir(exist_ok=True)
    output = dist / f"huddle-{version}-windows-x64.zip"
    with tempfile.TemporaryDirectory(dir=dist) as staging:
        tmp = Path(staging) / output.name
        with zipfile.ZipFile(tmp, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
            for name in (root / "package-files.txt").read_text(encoding="utf-8").splitlines():
                archive.write(skill / name, "huddle/" + name)
            archive.write(skill / "bin/huddle.cmd", "huddle/bin/huddle.cmd")
            for exe in (binary, binary.with_name("huddle-startup.exe")):
                archive.write(exe, "huddle/bin/windows-amd64/" + exe.name)
        size = tmp.stat().st_size
        tmp.replace(output)
    print(f"{output} ({size:,} bytes)")


if __name__ == "__main__":
    main()
