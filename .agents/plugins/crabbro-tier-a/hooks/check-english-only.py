#!/usr/bin/env python3
"""Warn about Han characters in repository files after an edit."""

import json
from pathlib import Path
import re
import sys
import unicodedata


HAN = re.compile(r"[\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff]")


def contains_han(line):
    return HAN.search(line) or any(
        ord(char) > 0xFFFF and unicodedata.name(char, "").startswith(
            ("CJK UNIFIED IDEOGRAPH-", "CJK COMPATIBILITY IDEOGRAPH-")
        )
        for char in line
    )


def target_path(payload, args, root):
    for key in ("file_path", "path", "Path", "TargetFile"):
        value = args.get(key)
        if isinstance(value, str) and value:
            break
    else:
        return None

    path = Path(value)
    if not path.is_absolute():
        base = payload.get("cwd")
        if not base:
            workspaces = payload.get("workspacePaths", [])
            if isinstance(workspaces, list):
                base = next(
                    (entry for entry in workspaces if isinstance(entry, str) and entry),
                    None,
                )
        path = (Path(base) if base else root) / path

    if ".git" in path.parts:
        return None
    path = path.resolve(strict=True)
    relative = path.relative_to(root)
    if ".git" in relative.parts or not path.is_file():
        return None
    return path


def main():
    payload = json.load(sys.stdin)
    camel_case = "toolCall" in payload
    args = payload["toolCall"]["args"] if camel_case else payload["tool_input"]
    root = Path(__file__).resolve().parents[4]
    path = target_path(payload, args, root)
    if path is None:
        return

    content = path.read_text(encoding="utf-8")
    if any(ord(char) < 32 and char not in "\t\n\r\f" for char in content):
        return

    lines = [
        number
        for number, line in enumerate(content.split("\n"), start=1)
        if contains_han(line)
    ]
    if not lines:
        return

    locations = ", ".join(map(str, lines[:10]))
    if len(lines) > 10:
        locations += ", ..."
    warning = (
        f"Crabbro Tier A English-only policy: {path.relative_to(root).as_posix()} "
        f"contains Han characters on {len(lines)} line(s) (line numbers: {locations}). "
        "Please use English throughout repository files."
    )
    if camel_case:
        result = {"overwriteResult": warning}
    else:
        result = {
            "hookSpecificOutput": {
                "hookEventName": "PostToolUse",
                "additionalContext": warning,
            }
        }
    print(json.dumps(result))


if __name__ == "__main__":
    try:
        main()
    except Exception:
        # The advisory hook must fail open for all malformed input and file errors.
        pass
