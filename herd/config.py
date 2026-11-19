"""agents.toml: profiles, main-agent defaults and limits."""

from __future__ import annotations

import os
import tomllib
from dataclasses import dataclass, field

from . import paths

KINDS = ("claude", "codex", "kimi", "grok", "agy")


@dataclass
class Profile:
    name: str
    kind: str
    args: list[str] = field(default_factory=list)
    after_start: list[str] = field(default_factory=list)
    use: str = ""


@dataclass
class Config:
    profiles: dict[str, Profile]
    mains: dict[str, Profile]
    limits: dict[str, int]
    source: str
    slots: dict[str, int] = field(default_factory=dict)
    running: dict[str, int] = field(default_factory=dict)


DEFAULT_LIMITS = {"max_depth": 1, "max_children": 4, "max_subagents": 10, "pair_rate": 20,
                  "min_free_disk_gb": 50, "disk_warn_gb": 100, "slot_ttl_min": 90, "unleased_cpu": 300,
                  "quiet_load": 4, "stall_minutes": 15, "capacity_hold_min": 10}
DEFAULT_SLOTS = {"build": 2, "quiet": 1, "gui": 1}
DEFAULT_RUNNING = {"claude": 2}  # turns running at once per CLI; account rate limits


def config_path() -> str:
    user = os.path.join(paths.CONFIG_DIR, "agents.toml")
    return user if os.path.exists(user) else os.path.join(paths.REPO, "agents.toml")


def _profile(name: str, data: dict, kind: str | None = None) -> Profile:
    kind = kind or data.get("kind")
    if kind not in KINDS:
        raise ValueError(f"profile {name!r}: kind must be one of {', '.join(KINDS)}")
    args = data.get("args", [])
    after = data.get("after_start", [])
    if not all(isinstance(a, str) for a in args) or not all(isinstance(a, str) for a in after):
        raise ValueError(f"profile {name!r}: args and after_start must be lists of strings")
    return Profile(name=name, kind=kind, args=list(args), after_start=list(after), use=str(data.get("use", "")).strip())


def load() -> Config:
    path = config_path()
    with open(path, "rb") as handle:
        data = tomllib.load(handle)
    profiles = {name: _profile(name, body) for name, body in data.get("profile", {}).items()}
    mains = {kind: _profile(f"main.{kind}", data.get("main", {}).get(kind, {}), kind) for kind in KINDS}
    limits = dict(DEFAULT_LIMITS)
    limits.update({k: int(v) for k, v in data.get("limits", {}).items()})
    slots = dict(DEFAULT_SLOTS)
    slots.update({k: max(1, int(v)) for k, v in data.get("slots", {}).items()})
    running = dict(DEFAULT_RUNNING)
    running.update({k: int(v) for k, v in data.get("running", {}).items()})
    return Config(profiles=profiles, mains=mains, limits=limits, source=path, slots=slots, running=running)
