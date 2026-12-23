#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
if [[ "${1:-}" == "--native-ui" ]]; then
	shift
	"$ROOT/scripts/build-desktop.sh" "$work/crabbro-ui" --native-ui
else
	"$ROOT/scripts/build-desktop.sh" "$work/crabbro-ui"
fi
(cd "$ROOT" && CGO_ENABLED=0 go build -o "$work/crabbrod" ./cmd/crabbrod)
"$work/crabbro-ui" "$@"
