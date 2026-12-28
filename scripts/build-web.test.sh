#!/usr/bin/env bash
# Focused behavior tests for scripts/build-web.sh using stub bun and docker.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

repo="$work/repo"
bin="$work/bin"
dockerbin="$work/dockerbin"
mvbin="$work/failmv"
mkdir -p "$repo/scripts" "$repo/web/src" "$repo/web/node_modules/dep" "$repo/web/dist" "$repo/cmd/crabbro-web" "$bin" "$dockerbin" "$mvbin"
cp "$root/scripts/build-web.sh" "$repo/scripts/"
chmod +x "$repo/scripts/build-web.sh"
echo lock > "$repo/web/bun.lock"
echo old > "$repo/web/dist/old-file"
echo sentinel > "$repo/web/node_modules/dep/marker"
echo logo > "$repo/cmd/crabbro-web/logo.png"
if grep -Fq 'rm -rf "$target"' "$repo/scripts/build-web.sh"; then
	fail "script must never remove target"
fi

cat > "$bin/bun" <<'EOF'
#!/usr/bin/env bash
echo "bun $*" >> "$LOG"
if [ "${FAKE_BUN_FAIL:-0}" = 1 ]; then exit 9; fi
EOF
cat > "$bin/docker" <<'EOF'
#!/usr/bin/env bash
echo "docker $*" >> "$LOG"
if [ "$1" = info ]; then exit "${FAKE_DOCKER_INFO_FAIL:-0}"; fi
[ "$1" = run ] || exit 1
host=""
prev=""
cmd=""
for arg in "$@"; do
	[ "$prev" = "-v" ] && host="${arg%:/work}"
	prev="$arg"
	cmd="$arg"
done
[ "${FAKE_DOCKER_FAIL:-0}" = 1 ] && exit 7
[ -s "$host/cmd/crabbro-web/logo.png" ] || { echo "staged logo.png missing" >&2; exit 1; }
mkdir -p "$host/web/node_modules"
echo container > "$host/web/node_modules/staged"
out="$host/cmd/crabbro-web/dist"
mkdir -p "$out"
echo built > "$out/index.html"
if [[ "$cmd" == *--manifest* ]]; then
	mkdir -p "$out/.vite"
	echo '{}' > "$out/.vite/manifest.json"
fi
EOF
cat > "$mvbin/mv" <<'EOF'
#!/usr/bin/env bash
if [ -n "${FAKE_MV_FAIL_TARGET:-}" ] && [ "$2" = "$FAKE_MV_FAIL_TARGET" ]; then
	case "$1" in
		*/.build-web.*/prev) ;;
		*/.build-web.*) exit 1 ;;
	esac
fi
exec /bin/mv "$@"
EOF
chmod +x "$bin/bun" "$bin/docker" "$mvbin/mv"
ln -s "$bin/docker" "$dockerbin/docker"

export LOG="$work/calls.log"
host_path="$bin:/usr/local/bin:/usr/bin:/bin"
docker_path="$dockerbin:/usr/bin:/bin"

# Host Bun runs the exact commands and never calls docker.
: > "$LOG"
PATH="$host_path" "$repo/scripts/build-web.sh"
grep -Fqx "bun install --frozen-lockfile" "$LOG" || fail "host bun install"
grep -Fqx "bun run build" "$LOG" || fail "host bun default build"
! grep -q '^docker ' "$LOG" || fail "host bun must not call docker"

: > "$LOG"
PATH="$host_path" "$repo/scripts/build-web.sh" "$work/host-out"
grep -Fqx "bun run build --outDir $work/host-out --manifest" "$LOG" || fail "host bun custom build"
! grep -q '^docker ' "$LOG" || fail "host bun custom must not call docker"

# Host Bun failure fails fast without falling back to Docker.
: > "$LOG"
if FAKE_BUN_FAIL=1 PATH="$host_path" "$repo/scripts/build-web.sh" >/dev/null 2>&1; then
	fail "host bun failure must exit non-zero"
fi
! grep -q '^docker ' "$LOG" || fail "host bun failure must not call docker"

# No Bun: Docker no-arg build produces default dist and leaves host files alone.
before="$(find "$repo/web/node_modules" | sort)"
: > "$LOG"
PATH="$docker_path" "$repo/scripts/build-web.sh"
grep -q "oven/bun:1.5.0" "$LOG" || fail "docker image tag"
grep -Fq -- "-u $(id -u):$(id -g)" "$LOG" || fail "docker uid/gid"
grep -Fq -- "-e HOME=/work/.home" "$LOG" || fail "docker writable HOME"
grep -q "bun install --frozen-lockfile" "$LOG" || fail "docker frozen lockfile"
grep -q "bun run --bun build$" "$LOG" || fail "docker default build command"
! grep -q -- "--manifest" "$LOG" || fail "default build must not pass --manifest"
[ -s "$repo/cmd/crabbro-web/dist/index.html" ] || fail "default dist missing"
[ -f "$repo/web/dist/old-file" ] || fail "host web business dist disturbed"
[ "$before" = "$(find "$repo/web/node_modules" | sort)" ] || fail "host node_modules changed"
mount="$(sed -n 's/.*-v \([^ ]*\):\/work.*/\1/p' "$LOG")"
case "$mount" in */crabbro-web-build.*) ;; *) fail "unexpected stage mount: $mount" ;; esac
case "$mount" in "$repo"/*) fail "stage mount must not expose host web tree: $mount" ;; esac
[ ! -e "$mount" ] || fail "stage directory not cleaned up"

# No Bun: Docker custom output build includes manifest; host node_modules untouched.
custom="$work/custom-out/"
before="$(find "$repo/web/node_modules" | sort)"
: > "$LOG"
PATH="$docker_path" "$repo/scripts/build-web.sh" "$custom"
grep -q -- "bun run --bun build --manifest" "$LOG" || fail "docker custom build command"
[ -s "$custom/index.html" ] || fail "custom index.html missing"
[ -s "$custom/.vite/manifest.json" ] || fail "custom manifest missing"
[ "$before" = "$(find "$repo/web/node_modules" | sort)" ] || fail "host node_modules changed on custom build"

# A failed Docker build preserves existing default dist and custom output.
echo keep > "$repo/cmd/crabbro-web/dist/index.html"
echo keep > "$custom/index.html"
if FAKE_DOCKER_FAIL=1 PATH="$docker_path" "$repo/scripts/build-web.sh" >/dev/null 2>&1; then
	fail "failed docker default build must exit non-zero"
fi
if FAKE_DOCKER_FAIL=1 PATH="$docker_path" "$repo/scripts/build-web.sh" "$custom" >/dev/null 2>&1; then
	fail "failed docker custom build must exit non-zero"
fi
[ "$(cat "$repo/cmd/crabbro-web/dist/index.html")" = keep ] || fail "default dist replaced on failure"
[ "$(cat "$custom/index.html")" = keep ] || fail "custom output replaced on failure"

# A swap failure restores existing target contents intact and exits non-zero.
rollback="$work/rollback-out"
mkdir -p "$rollback"
echo original > "$rollback/index.html"
echo extra > "$rollback/extra.txt"
if FAKE_MV_FAIL_TARGET="$rollback" PATH="$mvbin:$docker_path" "$repo/scripts/build-web.sh" "$rollback" >/dev/null 2>&1; then
	fail "swap failure must exit non-zero"
fi
[ "$(cat "$rollback/index.html")" = original ] || fail "existing target not restored after swap failure"
[ "$(cat "$rollback/extra.txt")" = extra ] || fail "existing extra file lost after swap failure"

# Missing logo fails clearly before docker run and preserves existing dist.
echo keep > "$repo/cmd/crabbro-web/dist/index.html"
rm "$repo/cmd/crabbro-web/logo.png"
: > "$LOG"
if output="$(PATH="$docker_path" "$repo/scripts/build-web.sh" 2>&1)"; then
	fail "missing logo must exit non-zero"
fi
case "$output" in *cmd/crabbro-web/logo.png*) ;; *) fail "missing logo error must name logo.png" ;; esac
! grep -q '^docker run ' "$LOG" || fail "missing logo must not invoke docker run"
[ "$(cat "$repo/cmd/crabbro-web/dist/index.html")" = keep ] || fail "missing logo must preserve existing dist"

# Explicit errors for an unavailable daemon and for missing bun and docker.
if output="$(FAKE_DOCKER_INFO_FAIL=1 PATH="$docker_path" "$repo/scripts/build-web.sh" 2>&1)"; then
	fail "docker daemon failure must exit non-zero"
fi
case "$output" in *"Docker daemon"*) ;; *) fail "missing docker daemon error" ;; esac

if output="$(PATH="$work/none:/usr/bin:/bin" "$repo/scripts/build-web.sh" 2>&1)"; then
	fail "missing bun and docker must exit non-zero"
fi
case "$output" in *bun*Docker*|*Docker*bun*) ;; *) fail "missing bun/docker error" ;; esac

echo "build-web tests passed"
