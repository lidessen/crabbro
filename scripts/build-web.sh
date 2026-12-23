#!/bin/sh
set -eu
cd "$(dirname "$0")/../web"
bun install --frozen-lockfile
if [ "$#" -gt 0 ]; then
	bun run build --outDir "$1" --manifest
else
	bun run build
fi
