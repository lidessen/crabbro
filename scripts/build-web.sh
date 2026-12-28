#!/usr/bin/env bash
# Build the desktop frontend with host Bun, falling back to Docker when Bun is missing.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
web="$root/web"
cd "$web"

if command -v bun >/dev/null 2>&1; then
	bun install --frozen-lockfile
	if [ "$#" -gt 0 ]; then
		bun run build --outDir "$1" --manifest
	else
		bun run build
	fi
	exit 0
fi

if ! command -v docker >/dev/null 2>&1; then
	echo "error: bun is not on PATH and docker is not available; install Bun or Docker to build the desktop frontend" >&2
	exit 1
fi
if ! docker info >/dev/null 2>&1; then
	echo "error: bun is not on PATH and the Docker daemon is not running or not accessible" >&2
	exit 1
fi

if [ "$#" -gt 0 ]; then
	case "$1" in
		/*) target="$1" ;;
		*) target="$web/$1" ;;
	esac
else
	target="$root/cmd/crabbro-web/dist"
fi
while [ "$target" != "/" ] && [ "${target%/}" != "$target" ]; do
	target="${target%/}"
done

# Stage into a temporary directory so the container mounts only staged sources
# and the host web/node_modules and dist are never mounted or modified.
stage="$(mktemp -d "${TMPDIR:-/tmp}/crabbro-web-build.XXXXXX")"
new=""
backup=""
cleanup() {
	if [ -n "$backup" ] && { [ -e "$backup/prev" ] || [ -L "$backup/prev" ]; } && [ ! -e "$target" ] && [ ! -L "$target" ]; then
		mv "$backup/prev" "$target" || { echo "error: unable to restore $target; backup left at $backup/prev" >&2; backup=""; }
	fi
	rm -rf "$stage"
	if [ -n "$new" ]; then rm -rf "$new"; fi
	if [ -n "$backup" ]; then rm -rf "$backup"; fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
mkdir -p "$stage/web" "$stage/cmd/crabbro-web" "$stage/.home"
if [ ! -f "$root/cmd/crabbro-web/logo.png" ]; then
	echo "error: cmd/crabbro-web/logo.png is missing; cannot build the desktop frontend" >&2
	exit 1
fi
cp "$root/cmd/crabbro-web/logo.png" "$stage/cmd/crabbro-web/logo.png"
COPYFILE_DISABLE=1 tar -C "$web" --exclude=node_modules --exclude=dist -cf - . | tar -C "$stage/web" -xf -

build_cmd='bun install --frozen-lockfile && bun run --bun build'
if [ "$#" -gt 0 ]; then
	build_cmd="$build_cmd --manifest"
fi
if ! docker run --rm -u "$(id -u):$(id -g)" -v "$stage:/work" -w /work/web \
	-e HOME=/work/.home oven/bun:1.5.0 sh -c "$build_cmd"; then
	echo "error: Docker build of the desktop frontend failed" >&2
	exit 1
fi
built="$stage/cmd/crabbro-web/dist"
if [ ! -s "$built/index.html" ]; then
	echo "error: Docker build did not produce index.html" >&2
	exit 1
fi
if [ "$#" -gt 0 ] && [ ! -s "$built/.vite/manifest.json" ]; then
	echo "error: Docker build did not produce .vite/manifest.json" >&2
	exit 1
fi

# Replace the target only after a successful build so failures preserve it.
mkdir -p "$(dirname "$target")"
new="$(mktemp -d "$(dirname "$target")/.build-web.XXXXXX")"
cp -R "$built/." "$new/"
if [ -e "$target" ] || [ -L "$target" ]; then
	backup="$(mktemp -d "$(dirname "$target")/.build-web-old.XXXXXX")"
	mv "$target" "$backup/prev"
fi
if ! mv "$new" "$target"; then
	if [ -n "$backup" ] && { [ -e "$backup/prev" ] || [ -L "$backup/prev" ]; } && [ ! -e "$target" ] && [ ! -L "$target" ]; then
		mv "$backup/prev" "$target" || echo "error: unable to restore $target from $backup/prev" >&2
	fi
	echo "error: failed to replace $target" >&2
	exit 1
fi
new=""
if [ -n "$backup" ]; then
	rm -rf "$backup"
	backup=""
fi
