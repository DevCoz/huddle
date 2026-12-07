# huddle (development)

`huddle/` is the skill, and the folder that gets distributed: `SKILL.md` for
agents, `README.md` / `README.zh-CN.md` for users, `references/setup.md` for
setting it up, `agents.json` for the default profiles, `herdr-plugin.toml`,
and `bin/huddle`, the launcher that unpacks and runs the platform's binary.
The Rust source is at the repository root (`Cargo.toml`, `src/`).

```bash
export PATH="$HOME/.cargo/bin:$PATH"   # rustup's stable toolchain (has the musl targets)
cargo test                             # unit tests
cargo build --release --target aarch64-apple-darwin
target/aarch64-apple-darwin/release/huddle selftest   # every installed CLI for real, a short turn each
./package.sh                           # the release zips, with the size gate
```

## Windows x64

On Windows 10 (1803 or later) or Windows 11, use the stable MSVC Rust
toolchain, Visual Studio C++ Build Tools with the Windows SDK, and Python 3.11+.
Run these commands in PowerShell at the repository root.

```powershell
cargo test --locked
python package-windows.py
python tests/windows_package.py (Get-Item "dist/huddle-$(Get-Content VERSION)-windows-x64.zip")
```

The package includes the skill, herdr plugin, CLI, and a GUI-subsystem sign-in
launcher. Both executables share one compressed archive. The installer creates
a shortcut to the launcher in the user's Startup folder. The packaging script
enforces the same 512 KiB limit as the Unix builds. The smoke test uses a
temporary profile and local MCP port.
CI adds `--check-user-path` on its disposable runner to verify the actual
user Path across installation and removal. Local unit tests use a private
registry subtree.

Release: bump the version in `VERSION`, `Cargo.toml` and
`huddle/herdr-plugin.toml`, run the selftest, then `./package.sh` builds
`aarch64-apple-darwin`, `x86_64-unknown-linux-musl` and
`aarch64-unknown-linux-musl` (stable Rust, linked with rust-lld) and writes
one zip per platform to `dist/huddle-<version>-<platform>.zip`: the `huddle/`
folder with that platform's binary as `bin/<os>-<arch>/huddle.tar.xz`. It
fails if any zip is over 512 KB, the store's limit, so watch binary size: the
release profile is tuned for it, and new crates need measuring first.
