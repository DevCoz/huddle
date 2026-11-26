# huddle (development)

`huddle/` is the skill, and the folder that gets distributed: `SKILL.md` for
agents, `README.md` / `README.zh-CN.md` for users, `references/setup.md` for
setting it up, `agents.toml` for the default profiles, `herdr-plugin.toml`,
and `bin/` with the launchers (`huddle`, `huddle.cmd`) and the per-platform
binaries `./package.sh` builds. The Go source is at the repository root
(`cmd/huddle`, `internal/`).

```bash
go test ./...                              # unit tests
scripts/build.sh                           # dev binaries into dist/bin/<os>-<arch>/
dist/bin/darwin-arm64/huddle selftest      # every installed CLI for real, a short turn each
./package.sh && huddle/bin/huddle install  # install from this checkout
```

Release: bump the version in `VERSION`, `internal/version/version.go` and
`huddle/herdr-plugin.toml`, run the selftest, then `./package.sh` builds the
four binaries (darwin/arm64, linux/amd64, linux/arm64, windows/amd64) into
`huddle/bin/` and `dist/huddle-<version>.zip` from the `huddle/` folder.
