"""Give every CLI the shared skills in ~/.agents/skills.

Codex, Kimi and Grok read ~/.agents/skills themselves. Claude Code reads only
~/.claude/skills but follows a symlink from there. agy reads only
~/.gemini/config/skills and asks for read_file permission whenever a skill
resolves outside it, so agy gets copies, refreshed when the source changes.

herd changes only what it put there: a symlink into ~/.agents/skills, or a copy
whose content still matches what herd wrote (recorded in skill-sync.json). A
folder of the same name that someone else made, or a copy someone edited, is
reported and left alone.
"""

from __future__ import annotations

import hashlib
import json
import os
import shutil

from . import paths

SOURCE = "~/.agents/skills"
LINKED = {"Claude Code": "~/.claude/skills"}
COPIED = {"Antigravity (agy)": "~/.gemini/config/skills"}
READERS = {"Codex": "~/.codex/skills", "Kimi": "~/.kimi-code/skills", "Grok": "~/.grok/skills"}
SKIP = {"__pycache__", ".DS_Store"}


def _dir(path: str) -> str:
    return os.path.expanduser(path)


def manifest_path() -> str:
    return os.path.join(paths.CONFIG_DIR, "skill-sync.json")


def load_manifest() -> dict:
    data = paths.read_json(manifest_path(), {})
    return data if isinstance(data, dict) else {}


def source_skills() -> dict[str, str]:
    """name -> folder for each skill in ~/.agents/skills."""
    root = _dir(SOURCE)
    try:
        names = sorted(os.listdir(root))
    except OSError:
        return {}
    return {name: os.path.join(root, name) for name in names
            if not name.startswith(".") and os.path.isfile(os.path.join(root, name, "SKILL.md"))}


def digest(folder: str) -> str:
    """Content hash of a skill folder (paths and bytes; caches ignored)."""
    h = hashlib.sha1()
    for root, dirs, files in os.walk(folder, followlinks=True):
        dirs[:] = sorted(d for d in dirs if d not in SKIP)
        for name in sorted(f for f in files if f not in SKIP):
            full = os.path.join(root, name)
            h.update(os.path.relpath(full, folder).encode() + b"\0")
            try:
                with open(full, "rb") as handle:
                    h.update(handle.read())
            except OSError:
                h.update(b"?")
            h.update(b"\0")
    return h.hexdigest()


def same_target(link: str, folder: str) -> bool:
    return os.path.realpath(link) == os.path.realpath(folder)


def plan() -> tuple[list[dict], list[str]]:
    """What sync would change, and what it will not touch (with why)."""
    actions: list[dict] = []
    notes: list[str] = []
    skills = source_skills()
    source_root = os.path.realpath(_dir(SOURCE))
    manifest = load_manifest()

    for cli, folder in LINKED.items():
        root = _dir(folder)
        for name, src in skills.items():
            target = os.path.join(root, name)
            if os.path.islink(target):
                if not same_target(target, src):
                    notes.append(f"{cli}: {target} links elsewhere ({os.readlink(target)}); left alone")
            elif os.path.isdir(target):
                if digest(target) == digest(src):
                    actions.append({"op": "relink", "cli": cli, "name": name, "target": target, "src": src})
                else:
                    notes.append(f"{cli}: {target} is its own folder and differs from {SOURCE}/{name}; left alone")
            elif os.path.lexists(target):
                notes.append(f"{cli}: {target} is a file; left alone")
            else:
                actions.append({"op": "link", "cli": cli, "name": name, "target": target, "src": src})
        for name in sorted(os.listdir(root)) if os.path.isdir(root) else []:
            target = os.path.join(root, name)
            if name in skills or not os.path.islink(target) or os.path.exists(target):
                continue
            pointed = os.path.normpath(os.path.join(root, os.readlink(target)))
            if os.path.dirname(pointed) in (source_root, os.path.normpath(_dir(SOURCE))):
                actions.append({"op": "unlink", "cli": cli, "name": name, "target": target})

    for cli, folder in COPIED.items():
        root = _dir(folder)
        written = manifest.get(cli, {})
        for name, src in skills.items():
            target = os.path.join(root, name)
            want = digest(src)
            if os.path.islink(target):
                if same_target(target, src):
                    actions.append({"op": "copy", "cli": cli, "name": name, "target": target, "src": src,
                                    "why": "replaces a symlink, which this CLI cannot read without a permission"})
                else:
                    notes.append(f"{cli}: {target} links elsewhere ({os.readlink(target)}); left alone")
            elif os.path.isdir(target):
                have = digest(target)
                if have == want:
                    if written.get(name) != want:
                        actions.append({"op": "adopt", "cli": cli, "name": name, "target": target, "digest": want})
                elif written.get(name) == have:
                    actions.append({"op": "update", "cli": cli, "name": name, "target": target, "src": src})
                else:
                    notes.append(f"{cli}: {target} differs from {SOURCE}/{name} and herd did not write it "
                                 "(or it was edited); left alone")
            elif os.path.lexists(target):
                notes.append(f"{cli}: {target} is a file; left alone")
            else:
                actions.append({"op": "copy", "cli": cli, "name": name, "target": target, "src": src})
        for name, recorded in sorted(written.items()):
            if name in skills:
                continue
            target = os.path.join(root, name)
            if not os.path.isdir(target) or os.path.islink(target):
                actions.append({"op": "forget", "cli": cli, "name": name})
            elif digest(target) == recorded:
                actions.append({"op": "remove", "cli": cli, "name": name, "target": target})
            else:
                notes.append(f"{cli}: {target} is gone from {SOURCE} but was edited since herd copied it; left alone")

    for cli, folder in READERS.items():
        root = _dir(folder)
        for name in skills:
            if os.path.lexists(os.path.join(root, name)):
                notes.append(f"{cli}: {root}/{name} duplicates {SOURCE}/{name} ({cli} reads both); "
                             "remove one of them")
    return actions, notes


def describe(action: dict) -> str:
    op, cli, name = action["op"], action["cli"], action["name"]
    return {
        "link": f"{cli}: link {action.get('target')} -> {SOURCE}/{name}",
        "relink": f"{cli}: replace the identical copy {action.get('target')} with a link to {SOURCE}/{name}",
        "unlink": f"{cli}: remove the link {action.get('target')} ({name} is gone from {SOURCE})",
        "copy": f"{cli}: copy {SOURCE}/{name} to {action.get('target')}"
                + (f" ({action['why']})" if action.get("why") else ""),
        "update": f"{cli}: refresh {action.get('target')} ({SOURCE}/{name} changed)",
        "adopt": f"{cli}: note {action.get('target')} as matching {SOURCE}/{name}",
        "remove": f"{cli}: remove herd's copy {action.get('target')} ({name} is gone from {SOURCE})",
        "forget": f"{cli}: forget {name} (its copy is already gone)",
    }[op]


def _copy(src: str, target: str) -> None:
    os.makedirs(os.path.dirname(target), exist_ok=True)
    tmp, old = target + ".herd-tmp", target + ".herd-old"
    for leftover in (tmp, old):
        if os.path.isdir(leftover) and not os.path.islink(leftover):
            shutil.rmtree(leftover)
    shutil.copytree(src, tmp, symlinks=False, ignore=shutil.ignore_patterns(*SKIP))
    if os.path.islink(target):
        os.remove(target)
    elif os.path.isdir(target):
        os.rename(target, old)
    os.rename(tmp, target)
    if os.path.isdir(old):
        shutil.rmtree(old)


def apply(actions: list[dict]) -> list[str]:
    manifest = load_manifest()
    done = []
    for action in actions:
        op, cli, name = action["op"], action["cli"], action["name"]
        target = action.get("target")
        if op in ("link", "relink"):
            if op == "relink":
                shutil.rmtree(target)
            os.makedirs(os.path.dirname(target), exist_ok=True)
            os.symlink(os.path.join(_dir(SOURCE), name), target)
        elif op == "unlink":
            os.remove(target)
        elif op in ("copy", "update"):
            _copy(action["src"], target)
            manifest.setdefault(cli, {})[name] = digest(target)
        elif op == "adopt":
            manifest.setdefault(cli, {})[name] = action["digest"]
        elif op == "remove":
            shutil.rmtree(target)
            manifest.get(cli, {}).pop(name, None)
        elif op == "forget":
            manifest.get(cli, {}).pop(name, None)
        done.append(describe(action))
    if any(a["op"] in ("copy", "update", "adopt", "remove", "forget") for a in actions):
        os.makedirs(os.path.dirname(manifest_path()), exist_ok=True)
        paths.atomic_write_json(manifest_path(), manifest)
    return done


def sync(dry_run: bool = False) -> tuple[list[str], list[str]]:
    actions, notes = plan()
    if dry_run:
        return [describe(a) for a in actions], notes
    return apply(actions), notes


def table() -> list[tuple[str, dict[str, str]]]:
    """Each shared skill and how each CLI gets it, for herd skills."""
    rows = []
    for name, src in source_skills().items():
        try:
            with open(os.path.join(src, "SKILL.md"), encoding="utf-8") as handle:
                manual = "disable-model-invocation: true" in handle.read(4000).split("\n---", 1)[0]
        except OSError:
            manual = False
        cells = {cli: "reads it" for cli in READERS}
        for cli, folder in LINKED.items():
            target = os.path.join(_dir(folder), name)
            cells[cli] = "link" if os.path.islink(target) and same_target(target, src) else \
                ("own copy" if os.path.isdir(target) else "missing")
        manifest = load_manifest()
        for cli, folder in COPIED.items():
            target = os.path.join(_dir(folder), name)
            if os.path.islink(target):
                cells[cli] = "link (unreadable)"
            elif os.path.isdir(target):
                cells[cli] = "copy" if digest(target) == digest(src) else \
                    ("stale copy" if manifest.get(cli, {}).get(name) == digest(target) else "own copy")
            else:
                cells[cli] = "missing"
        rows.append((name + (" (manual)" if manual else ""), cells))
    return rows
