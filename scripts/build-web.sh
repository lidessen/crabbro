#!/bin/sh
set -eu
cd "$(dirname "$0")/../web"
if [ ! -d node_modules ]; then bun install; fi
bun run build
