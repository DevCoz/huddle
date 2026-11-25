"""agents.toml: subagent profiles, main-agent arguments and limits."""

from __future__ import annotations

import os
import tomllib
from dataclasses import dataclass, field

from . import paths

KINDS = ("claude", "codex", "kimi", "grok", "agy")
DEFAULT_LIMITS = {"max_children": 4, "max_subagents": 10}


@dataclass
class Profile:
    name: str
    kind: str
    args: list[str] = field(default_factory=list)
    after_start: list[str] = field(default_factory=list)
    first_prompt_prefix: str = ""
    use: str = ""


@dataclass
class Config:
    profiles: dict[str, Profile]
    mains: dict[str, Profile]
    limits: dict[str, int]
    source: str


def config_path() -> str:
    user = os.path.join(paths.CONFIG_DIR, "agents.toml")
    return user if os.path.exists(user) else os.path.join(paths.SKILL_DIR, "agents.toml")


def _profile(name: str, data: dict, kind: str | None = None) -> Profile:
    kind = kind or data.get("kind")
    if kind not in KINDS:
        raise ValueError(f"profile {name!r}: kind must be one of {', '.join(KINDS)}")
    args = data.get("args", [])
    after = data.get("after_start", [])
    if not all(isinstance(a, str) for a in args) or not all(isinstance(a, str) for a in after):
        raise ValueError(f"profile {name!r}: args and after_start must be lists of strings")
    prefix = data.get("first_prompt_prefix", "")
    if not isinstance(prefix, str):
        raise ValueError(f"profile {name!r}: first_prompt_prefix must be a string")
    return Profile(name=name, kind=kind, args=list(args), after_start=list(after), first_prompt_prefix=prefix.strip(),
                   use=str(data.get("use", "")).strip())


def load() -> Config:
    path = config_path()
    with open(path, "rb") as handle:
        data = tomllib.load(handle)
    profiles = {name: _profile(name, body) for name, body in data.get("profile", {}).items()}
    mains = {kind: _profile(f"main.{kind}", data.get("main", {}).get(kind, {}), kind) for kind in KINDS}
    limits = dict(DEFAULT_LIMITS)
    limits.update({k: int(v) for k, v in data.get("limits", {}).items() if k in DEFAULT_LIMITS})
    return Config(profiles=profiles, mains=mains, limits=limits, source=path)
