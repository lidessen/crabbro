#!/usr/bin/env python3
"""Warn when an edit leaves CJK Han characters in this Tier A English-only repo.

Portable Agent Plugins 1.1.0 PostToolUse hook (fail-open): malformed input,
non-edit tools, missing files, binary files, and paths outside the repository
all produce `{}` and exit 0.
"""

from __future__ import annotations

import json
import re
import sys
import unicodedata
from pathlib import Path

REPO_NAME = "Crabbro"
WRITE_TOOLS = {
    "edit_file",
    "write_file",
    "replace_file_content",
    "write_to_file",
    "multi_replace_file_content",
    "Edit",
    "Write",
}
PATH_KEYS = (
    "file_path",
    "Path",
    "path",
    "TargetFile",
    "targetFile",
    "filePath",
    "AbsolutePath",
)
SKIP_PARTS = {".git", "node_modules", "dist"}
HAN_RE = re.compile(r"[\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff]")
MAX_REPORTED_LINES = 5
MAX_EXCERPT_CHARS = 80


def emit(payload: dict | None = None) -> None:
    print(json.dumps(payload or {}, ensure_ascii=False, separators=(",", ":")))


def contains_han(line: str) -> bool:
    if HAN_RE.search(line):
        return True
    return any(
        ord(ch) > 0xFFFF
        and unicodedata.name(ch, "").startswith(
            ("CJK UNIFIED IDEOGRAPH-", "CJK COMPATIBILITY IDEOGRAPH-")
        )
        for ch in line
    )


def extract_tool_and_args(payload: object) -> tuple[bool, str, dict] | None:
    if not isinstance(payload, dict):
        return None
    if "toolCall" in payload and isinstance(payload["toolCall"], dict):
        tc = payload["toolCall"]
        name = tc.get("name") if isinstance(tc.get("name"), str) else ""
        args = tc.get("args") if isinstance(tc.get("args"), dict) else {}
        return True, name, args
    if "tool_input" in payload:
        name = payload.get("tool_name") if isinstance(payload.get("tool_name"), str) else ""
        args = payload.get("tool_input") if isinstance(payload.get("tool_input"), dict) else {}
        return False, name, args
    return None


def resolve_target(raw_path: str, payload: dict, repo_root: Path) -> Path | None:
    raw = Path(raw_path).expanduser()
    candidates: list[Path] = []
    if raw.is_absolute():
        candidates.append(raw)
    else:
        payload_cwd = payload.get("cwd")
        if isinstance(payload_cwd, str) and payload_cwd:
            candidates.append(Path(payload_cwd) / raw)
        workspaces = payload.get("workspacePaths")
        if isinstance(workspaces, list):
            for entry in workspaces:
                if isinstance(entry, str) and entry:
                    candidates.append(Path(entry) / raw)
                    break
        candidates.append(Path.cwd() / raw)
        candidates.append(repo_root / raw)

    resolved_root = repo_root.resolve()
    for candidate in candidates:
        try:
            resolved = candidate.resolve(strict=True)
        except OSError:
            continue
        if resolved != resolved_root and resolved_root not in resolved.parents:
            continue
        if resolved.is_file():
            return resolved
    return None


def warning_for(target: Path, repo_root: Path) -> str | None:
    try:
        relative = target.relative_to(repo_root.resolve())
    except ValueError:
        return None
    if any(part in SKIP_PARTS for part in relative.parts):
        return None

    try:
        data = target.read_bytes()
    except OSError:
        return None
    if b"\x00" in data:
        return None
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError:
        return None

    offending: list[tuple[int, str]] = []
    for number, line in enumerate(text.splitlines(), start=1):
        if contains_han(line):
            excerpt = " ".join(line.strip().split())
            if len(excerpt) > MAX_EXCERPT_CHARS:
                excerpt = excerpt[: MAX_EXCERPT_CHARS - 3] + "..."
            offending.append((number, excerpt))

    if not offending:
        return None

    shown = offending[:MAX_REPORTED_LINES]
    line_numbers = ", ".join(str(number) for number, _ in shown)
    if len(offending) > len(shown):
        line_numbers += f" (+{len(offending) - len(shown)} more)"
    excerpts = "; ".join(f'line {number}: "{excerpt}"' for number, excerpt in shown)
    return (
        f"{REPO_NAME} Tier A English-only policy: {relative.as_posix()} contains "
        f"CJK Han characters on line(s) {line_numbers}: {excerpts}. "
        "The edit is already on disk; please translate those lines to English."
    )


def main() -> None:
    payload = json.loads(sys.stdin.buffer.read())
    parsed = extract_tool_and_args(payload)
    if parsed is None:
        emit()
        return

    camel_case, tool_name, args = parsed
    if tool_name and tool_name not in WRITE_TOOLS:
        emit()
        return

    raw_path = next(
        (args[k] for k in PATH_KEYS if isinstance(args.get(k), str) and args[k]),
        None,
    )
    if raw_path is None:
        emit()
        return

    repo_root = Path(__file__).resolve().parents[4]
    target = resolve_target(raw_path, payload, repo_root)
    if target is None:
        emit()
        return

    warning = warning_for(target, repo_root)
    if warning is None:
        emit()
        return

    if camel_case:
        emit({"overwriteResult": warning})
    else:
        emit(
            {
                "hookSpecificOutput": {
                    "hookEventName": "PostToolUse",
                    "additionalContext": warning,
                }
            }
        )


if __name__ == "__main__":
    try:
        main()
    except Exception:
        emit()
