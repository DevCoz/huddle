# huddle (development)

`huddle/` is the skill, and the folder that gets distributed: `SKILL.md` for
agents, `README.md` / `README.zh-CN.md` for users, `references/setup.md` for
setting it up, `bin/huddle` and `lib/huddle/` for the program.

```bash
python3 -m unittest discover -s tests     # screen and transcript parsers
huddle/bin/huddle selftest                # every installed CLI for real, in its own herdr session
huddle/bin/huddle install                 # install from this checkout
```

Release: bump `__version__` in `huddle/lib/huddle/__init__.py` and `version` in
`huddle/herdr-plugin.toml`, run the selftest, then `./package.sh` builds
`dist/huddle-<version>.zip` from the `huddle/` folder.
