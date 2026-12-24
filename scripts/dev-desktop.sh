#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
"$ROOT/scripts/build-desktop.sh" "$work/crabbro-ui"
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$work/crabbrod" ./cmd/crabbrod)
"$work/crabbro-ui" "$@"
