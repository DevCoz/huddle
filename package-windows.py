"""Build the Windows x64 skill zip with Python 3.11+ and the Rust MSVC toolchain."""

import io
import lzma
import os
from pathlib import Path
import subprocess
import tarfile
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
    tar = io.BytesIO()
    with tarfile.open(fileobj=tar, mode="w", format=tarfile.USTAR_FORMAT) as archive:
        for file in (binary, binary.with_name("huddle-startup.exe")):
            member = tarfile.TarInfo(file.name)
            member.size = file.stat().st_size
            with file.open("rb") as src:
                archive.addfile(member, src)
    packed = lzma.compress(tar.getvalue(), filters=[
        {"id": lzma.FILTER_X86},
        {"id": lzma.FILTER_LZMA2, "preset": 9 | lzma.PRESET_EXTREME, "lc": 4, "pb": 0},
    ])
    dist = root / "dist"
    dist.mkdir(exist_ok=True)
    output = dist / f"huddle-{version}-windows-x64.zip"
    with tempfile.TemporaryDirectory(dir=dist) as staging:
        tmp = Path(staging) / output.name
        with zipfile.ZipFile(tmp, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
            for name in (root / "package-files.txt").read_text(encoding="utf-8").splitlines():
                archive.write(skill / name, "huddle/" + name)
            archive.write(skill / "bin/huddle.cmd", "huddle/bin/huddle.cmd")
            archive.writestr("huddle/bin/windows-amd64/huddle.tar.xz", packed, zipfile.ZIP_STORED)
        size = tmp.stat().st_size
        if size > 512 * 1024:
            raise SystemExit(f"{size:,} bytes exceeds the 512 KiB store limit")
        tmp.replace(output)
    print(f"{output} ({size:,} bytes)")


if __name__ == "__main__":
    main()
