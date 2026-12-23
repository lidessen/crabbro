#!/usr/bin/env bash
# Build the desktop host with a freshly built, validated frontend.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
out="${1:?Usage: build-desktop.sh OUTPUT [--native-ui] [go build flags]}"
shift
case "$out" in
	/*) ;;
	*) out="$PWD/$out" ;;
esac
cd "$ROOT"
if [[ "${1:-}" == "--native-ui" ]]; then
	shift
	CGO_ENABLED=0 go build -trimpath "$@" -o "$out" ./cmd/crabbro-ui
	exit
fi

# Stage inside the module for internal imports, outside normal ./... discovery.
# Never overwrite the checked-in embed assets while building a desktop binary.
stage="$(mktemp -d "$ROOT/cmd/.desktop-build.XXXXXX")"
trap 'find "$stage" -depth -delete' EXIT
trap 'exit 1' HUP INT TERM
cp "$ROOT"/cmd/crabbro-web/*.go "$ROOT"/cmd/crabbro-web/*.png "$stage/"
"$ROOT/scripts/build-web.sh" "$stage/dist" || { echo "error: desktop frontend build failed" >&2; exit 1; }
[[ -s "$stage/dist/index.html" ]] || { echo "error: desktop frontend index.html missing or empty" >&2; exit 1; }
[[ -s "$stage/dist/.vite/manifest.json" ]] || { echo "error: desktop frontend manifest missing or empty" >&2; exit 1; }
CGO_ENABLED=0 go test -run '^TestEmbeddedFrontend$' "$stage" || { echo "error: desktop frontend embed validation failed" >&2; exit 1; }
CGO_ENABLED=0 go build -trimpath "$@" -o "$out" "$stage" || { echo "error: desktop host build failed" >&2; exit 1; }
