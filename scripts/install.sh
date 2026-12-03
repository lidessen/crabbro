#!/usr/bin/env bash
# Install Crabbro from this checkout.
#
# macOS: build the CLI, daemon, and MyGo UI, wrap them in Crabbro.app, and
# replace /Applications/Crabbro.app. Contents/MacOS/crabbro-ui is the UI
# when that build succeeds, and a launcher that starts the daemon otherwise
# (the name keeps the app's executable off the CLI's: macOS filesystems are
# case-insensitive, so Crabbro would overwrite crabbro).
#
# Linux and other Unix: install the CLI binaries into a prefix. The .app
# bundle is macOS-only.
#
# This script does not trust the MITM CA and does not change the system proxy.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
APP_NAME="Crabbro"
BUNDLE_ID="dev.crabbro.app"
MIN_GO_MAJOR=1
MIN_GO_MINOR=26

APP_DIR="/Applications"
PREFIX=""
LINK_CLI=1
DRY_RUN=0
UNINSTALL=0
NO_RESTART=0
WAS_UI_RUNNING=0
WAS_DAEMON_RUNNING=0
WAS_LAUNCHD_MANAGED=0
OS="$(uname -s)"

usage() {
	cat <<'EOF'
Usage: ./scripts/install.sh [options]

Build this checkout and install it locally.

  --app-dir DIR     Directory that receives Crabbro.app (macOS, default /Applications).
  --prefix DIR      CLI location. A path ending in /bin is used as-is; otherwise
                    DIR/bin is used. On macOS, if --app-dir is omitted and DIR's
                    name is Applications, DIR is also where the .app is placed.
  --no-cli-link     Do not link crabbro onto PATH.
  --no-restart      Do not restart components after installation.
  --dry-run         Print the actions and do not change disk or stop processes.
  --uninstall       Remove the app bundle and the CLI links this script installed.
  -h, --help        Show this help.

Examples:
  ./scripts/install.sh
  ./scripts/install.sh --app-dir "$HOME/Applications"
  ./scripts/install.sh --prefix "$HOME/.local"
  ./scripts/install.sh --dry-run
  ./scripts/install.sh --uninstall

After a macOS install the script does not trust a CA or set a proxy. Run:
  crabbro daemon start
  crabbro mitm install-ca
EOF
}

die() {
	echo "error: $*" >&2
	exit 1
}

log() {
	echo "$@"
}

expand_path() {
	local p=$1
	case "$p" in
	\~) printf '%s\n' "$HOME" ;;
	\~/*) printf '%s\n' "$HOME/${p#\~/}" ;;
	*) printf '%s\n' "$p" ;;
	esac
}

run() {
	if [[ "$DRY_RUN" -eq 1 ]]; then
		printf 'dry-run:'
		printf ' %q' "$@"
		printf '\n'
		return 0
	fi
	"$@"
}

srun() {
	if [[ -n "${SUDO:-}" ]]; then
		run sudo "$@"
	else
		run "$@"
	fi
}

need_go() {
	if ! command -v go >/dev/null 2>&1; then
		die "go is not installed. Crabbro needs Go ${MIN_GO_MAJOR}.${MIN_GO_MINOR} or newer."
	fi
	local line ver major rest minor
	line="$(go version 2>/dev/null || true)"
	ver="$(printf '%s\n' "$line" | awk '{print $3}' | sed 's/^go//')"
	major="${ver%%.*}"
	rest="${ver#*.}"
	minor="${rest%%.*}"
	if [[ -z "$major" || -z "$minor" || "$major" == "$ver" ]]; then
		die "could not parse the Go version from: ${line:-<empty>}"
	fi
	if [[ "$major" -lt "$MIN_GO_MAJOR" ]] || { [[ "$major" -eq "$MIN_GO_MAJOR" ]] && [[ "$minor" -lt "$MIN_GO_MINOR" ]]; }; then
		die "Go ${ver} is too old. Crabbro needs Go ${MIN_GO_MAJOR}.${MIN_GO_MINOR} or newer (go.mod asks for 1.26.3)."
	fi
	log "using $(go version)"
}

git_version() {
	local desc commit
	desc="$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || true)"
	commit="$(git -C "$ROOT" rev-parse --short=12 HEAD 2>/dev/null || echo unknown)"
	if [[ "$desc" =~ ^v?([0-9]+\.[0-9]+\.[0-9]+) ]]; then
		VERSION="${BASH_REMATCH[1]}"
	else
		VERSION="0.1.0"
	fi
	COMMIT="$commit"
	if [[ "$desc" =~ ^[0-9a-f]+$ ]]; then
		BUILD="$commit"
	else
		BUILD="${desc:-$commit}"
	fi
}

build_bins() {
	local out=$1
	local ldflags
	ldflags="-s -w -X github.com/lidessen/crabbro/internal/version.Version=${VERSION} -X github.com/lidessen/crabbro/internal/version.Commit=${COMMIT}"
	mkdir -p "$out"
	log "building crabbro, crabbrod, and crabbro-plugin-host (${VERSION} ${COMMIT})"
	(
		cd "$ROOT"
		CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$out/crabbro" ./cmd/crabbro
		CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$out/crabbrod" ./cmd/crabbrod
		CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$out/crabbro-plugin-host" ./cmd/crabbro-plugin-host
		if [[ "$OS" == "Darwin" ]]; then
			# The UI is optional: when its build fails the bundle keeps the
			# launcher, which starts the daemon as before.
			log "building crabbro-ui (the Crabbro.app window)"
			if CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$out/crabbro-ui" ./cmd/crabbro-ui; then
				touch "$out/crabbro-ui.ok"
			else
				log "warning: crabbro-ui did not build; Crabbro.app will start the daemon without a window"
			fi
		fi
	)
}

resolve_dirs() {
	if [[ -n "$PREFIX" ]]; then
		PREFIX="$(expand_path "$PREFIX")"
		local base
		base="$(basename "$PREFIX")"
		if [[ "$OS" == "Darwin" && -z "${APP_DIR_SET:-}" && "$base" == "Applications" ]]; then
			APP_DIR="$PREFIX"
			CLI_DIR=""
		elif [[ "$base" == "bin" ]]; then
			CLI_DIR="$PREFIX"
		else
			CLI_DIR="${PREFIX}/bin"
		fi
	fi
	if [[ -z "${CLI_DIR:-}" ]]; then
		if [[ -w /usr/local/bin ]] || [[ "$DRY_RUN" -eq 1 && "$OS" == "Darwin" ]]; then
			CLI_DIR="/usr/local/bin"
		else
			CLI_DIR="${HOME}/.local/bin"
		fi
	fi
	APP_DIR="$(expand_path "$APP_DIR")"
}

warn_path() {
	local dir=$1 entry
	local IFS=':'
	for entry in $PATH; do
		if [[ "$entry" == "$dir" ]]; then
			return 0
		fi
	done
	log "warning: ${dir} is not on PATH. Add it to your shell profile, for example:"
	log "  export PATH=\"${dir}:\$PATH\""
}

record_running() {
	pgrep -x crabbro-ui >/dev/null 2>&1 && WAS_UI_RUNNING=1
	pgrep -x crabbrod >/dev/null 2>&1 && WAS_DAEMON_RUNNING=1
	if [[ "$OS" == "Darwin" ]] && { launchctl print "gui/$(id -u)/io.crabbro.daemon" >/dev/null 2>&1 || launchctl list io.crabbro.daemon >/dev/null 2>&1; }; then
		WAS_LAUNCHD_MANAGED=1
	fi
	return 0
}

wait_for_exit() {
	local name=$1 i
	for ((i=0; i<25; i++)); do
		pgrep -x "$name" >/dev/null 2>&1 || return 0
		sleep 0.2
	done
	if pgrep -x "$name" >/dev/null 2>&1; then
		log "forcing ${name} to stop"
		pkill -KILL -x "$name" || true
	fi
}

stop_running() {
	if [[ "$DRY_RUN" -eq 1 ]]; then
		log "dry-run: would quit a running crabbro-ui and stop an unmanaged crabbrod"
		if [[ "$WAS_LAUNCHD_MANAGED" -eq 1 ]]; then
			log "dry-run: LaunchAgent io.crabbro.daemon manages crabbrod"
		fi
		return 0
	fi
	if [[ "$OS" == "Darwin" && "$WAS_UI_RUNNING" -eq 1 ]]; then
		osascript -e 'quit app "Crabbro"' >/dev/null 2>&1 || true
		pkill -TERM -x crabbro-ui || true
		wait_for_exit crabbro-ui
	fi
	if [[ "$OS" == "Darwin" && "$WAS_LAUNCHD_MANAGED" -eq 1 ]]; then
		log "LaunchAgent io.crabbro.daemon manages crabbrod; it will be kickstarted after install unless restart is disabled"
		return 0
	fi
	if [[ "$WAS_DAEMON_RUNNING" -eq 1 ]]; then
		local cli="${STOP_CLI:-}"
		if [[ -z "$cli" && -x "${CLI_DIR}/crabbro" ]]; then
			cli="${CLI_DIR}/crabbro"
		elif [[ -z "$cli" ]] && command -v crabbro >/dev/null 2>&1; then
			cli="$(command -v crabbro)"
		fi
		if [[ -z "$cli" ]] || ! "$cli" daemon stop; then
			pkill -TERM -x crabbrod || true
		fi
		wait_for_exit crabbrod
	fi
}

restart_running() {
	if [[ "$NO_RESTART" -eq 1 ]]; then
		log "skipping restart (--no-restart)"
		return 0
	fi
	if [[ "$DRY_RUN" -eq 1 ]]; then
		log "dry-run: would restart previously running components"
		return 0
	fi
	if [[ "$OS" == "Darwin" && "$WAS_LAUNCHD_MANAGED" -eq 1 ]]; then
		launchctl kickstart -k "gui/$(id -u)/io.crabbro.daemon" || true
	elif [[ "$WAS_DAEMON_RUNNING" -eq 1 ]]; then
		local cli="${CLI_DIR}/crabbro"
		if [[ "$OS" == "Darwin" ]]; then
			cli="${APP_DIR}/${APP_NAME}.app/Contents/MacOS/crabbro"
		fi
		"$cli" daemon start || true
	fi
	if [[ "$OS" == "Darwin" && "$WAS_UI_RUNNING" -eq 1 ]]; then
		open "${APP_DIR}/${APP_NAME}.app" || true
	fi
}

write_plist() {
	local dest=$1 ui=$2
	local lsuielement=""
	if [[ "$ui" != "1" ]]; then
		lsuielement=$'\t<key>LSUIElement</key>\n\t<true/>'
	fi
	cat >"$dest" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>${APP_NAME}</string>
	<key>CFBundleDisplayName</key>
	<string>${APP_NAME}</string>
	<key>CFBundleIdentifier</key>
	<string>${BUNDLE_ID}</string>
	<key>CFBundleVersion</key>
	<string>${BUILD}</string>
	<key>CFBundleShortVersionString</key>
	<string>${VERSION}</string>
	<key>CFBundleExecutable</key>
	<string>crabbro-ui</string>
	<key>CFBundleIconFile</key>
	<string>Crabbro.icns</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>LSMinimumSystemVersion</key>
	<string>12.0</string>
${lsuielement}
	<key>NSHighResolutionCapable</key>
	<true/>
</dict>
</plist>
EOF
}

# write_launcher is the crabbro-ui executable when the UI did not build:
# a script that starts the daemon, as double-clicking the app should. The
# name keeps it off the CLI's: macOS filesystems are case-insensitive, so a
# file named Crabbro would overwrite the crabbro binary beside it.
write_launcher() {
	local dest=$1
	cat >"$dest" <<'EOF'
#!/bin/bash
# Finder launches this with no arguments. The UI binary replaces this file
# when it builds. The CLI and daemon stay beside it so `crabbro daemon
# start` finds crabbrod.
set -euo pipefail
dir="$(cd "$(dirname "$0")" && pwd)"
if [[ $# -eq 0 ]]; then
	exec "$dir/crabbro" daemon start
fi
exec "$dir/crabbro" "$@"
EOF
	chmod 755 "$dest"
}

assemble_app() {
	local bins=$1 stage=$2
	local app="${stage}/${APP_NAME}.app"
	local macos="${app}/Contents/MacOS"
	local res="${app}/Contents/Resources"
	local ui=0
	mkdir -p "$macos" "$res"
	cp "$ROOT/assets/logos/crabbro-crab-coral.icns" "$res/Crabbro.icns"
	cp "$bins/crabbro" "$bins/crabbrod" "$bins/crabbro-plugin-host" "$macos/"
	chmod 755 "$macos/crabbro" "$macos/crabbrod" "$macos/crabbro-plugin-host"
	if [[ -x "$bins/crabbro-ui" && -f "$bins/crabbro-ui.ok" ]]; then
		# The window: it talks to the daemon over the control socket, so the
		# daemon keeps running when the window closes.
		cp "$bins/crabbro-ui" "$macos/crabbro-ui"
		chmod 755 "$macos/crabbro-ui"
		ui=1
	else
		write_launcher "$macos/crabbro-ui"
	fi
	write_plist "${app}/Contents/Info.plist" "$ui"
	if [[ "$ui" -eq 1 ]]; then
		cat >"${res}/README.txt" <<EOF
Crabbro ${VERSION} (${COMMIT})

Contents/MacOS holds:
  crabbro-ui              the desktop UI (MyGo native window)
  crabbro                 CLI
  crabbrod                daemon
  crabbro-plugin-host     plugin host entry

Double-clicking the app opens the window, which starts the daemon if it is
not running. Closing the window leaves capture, rules, and MITM running.
EOF
	else
		cat >"${res}/README.txt" <<EOF
Crabbro ${VERSION} (${COMMIT})

This bundle has no window in this build; the UI binary did not compile.
Contents/MacOS holds:
  crabbro-ui              launcher (double-click starts the daemon)
  crabbro                 CLI
  crabbrod                daemon
  crabbro-plugin-host     plugin host entry

Re-run scripts/install.sh once the UI builds to replace this app in place.
EOF
	fi
}

codesign_and_unquarantine() {
	local app=$1
	if [[ "$DRY_RUN" -eq 1 ]]; then
		log "dry-run: codesign --force --deep --sign - ${app}"
		log "dry-run: xattr -dr com.apple.quarantine ${app}"
		return 0
	fi
	if command -v codesign >/dev/null 2>&1; then
		codesign --force --deep --sign - "$app"
	else
		log "warning: codesign is not available; Gatekeeper may block the app"
	fi
	if command -v xattr >/dev/null 2>&1; then
		xattr -dr com.apple.quarantine "$app" 2>/dev/null || true
	fi
}

link_cli_into() {
	local bin_dir=$1
	local target_dir=$2
	if [[ "$LINK_CLI" -eq 0 ]]; then
		log "skipping CLI link (--no-cli-link)"
		return 0
	fi
	local name
	for name in crabbro crabbrod crabbro-plugin-host; do
		srun ln -sfn "${target_dir}/${name}" "${bin_dir}/${name}"
	done
	warn_path "$bin_dir"
}

replace_app() {
	local new_app=$1
	local dest="${APP_DIR}/${APP_NAME}.app"
	local backup="${APP_DIR}/.${APP_NAME}.app.previous"
	if [[ ! -d "$APP_DIR" ]]; then
		srun mkdir -p "$APP_DIR"
	fi
	if [[ -e "$dest" ]]; then
		srun rm -rf "$backup"
		srun mv "$dest" "$backup"
	fi
	if ! srun mv "$new_app" "$dest"; then
		if [[ -e "$backup" ]]; then
			srun mv "$backup" "$dest" || true
		fi
		die "could not move the new app into ${dest}; the previous bundle was put back if it was still there"
	fi
	srun rm -rf "$backup"
	log "installed ${dest}"
}

install_macos() {
	local work bins app
	if [[ "$DRY_RUN" -eq 1 ]]; then
		log "dry-run: would build into a temp dir and assemble ${APP_NAME}.app"
		log "dry-run: bundle id ${BUNDLE_ID}, version ${VERSION} (${COMMIT}), Crabbro is the UI when it builds"
		log "dry-run: would replace ${APP_DIR}/${APP_NAME}.app"
		link_cli_into "$CLI_DIR" "${APP_DIR}/${APP_NAME}.app/Contents/MacOS"
		codesign_and_unquarantine "${APP_DIR}/${APP_NAME}.app"
		return 0
	fi
	work="$(mktemp -d "${TMPDIR:-/tmp}/crabbro-install.XXXXXX")"
	bins="${work}/bin"
	build_bins "$bins"
	assemble_app "$bins" "$work"
	STOP_CLI="$bins/crabbro" stop_running
	app="${work}/${APP_NAME}.app"
	replace_app "$app"
	codesign_and_unquarantine "${APP_DIR}/${APP_NAME}.app"
	link_cli_into "$CLI_DIR" "${APP_DIR}/${APP_NAME}.app/Contents/MacOS"
	rm -rf "$work"
}

install_cli_only() {
	local work
	log "this system is ${OS}. Crabbro.app is macOS-only; installing the CLI binaries."
	if [[ "$DRY_RUN" -eq 1 ]]; then
		log "dry-run: would build crabbro, crabbrod, and crabbro-plugin-host into ${CLI_DIR}"
		warn_path "$CLI_DIR"
		return 0
	fi
	work="$(mktemp -d "${TMPDIR:-/tmp}/crabbro-install.XXXXXX")"
	build_bins "$work"
	STOP_CLI="$work/crabbro" stop_running
	srun mkdir -p "$CLI_DIR"
	srun cp "$work/crabbro" "$work/crabbrod" "$work/crabbro-plugin-host" "$CLI_DIR/"
	srun chmod 755 "$CLI_DIR/crabbro" "$CLI_DIR/crabbrod" "$CLI_DIR/crabbro-plugin-host"
	rm -rf "$work"
	warn_path "$CLI_DIR"
	log "installed crabbro, crabbrod, and crabbro-plugin-host in ${CLI_DIR}"
}

uninstall() {
	local dest="${APP_DIR}/${APP_NAME}.app"
	stop_running
	if [[ "$OS" == "Darwin" ]]; then
		if [[ -e "$dest" || "$DRY_RUN" -eq 1 ]]; then
			srun rm -rf "$dest"
			log "removed ${dest}"
		fi
		if [[ "$LINK_CLI" -eq 1 ]]; then
			local name link
			for name in crabbro crabbrod crabbro-plugin-host; do
				link="${CLI_DIR}/${name}"
				if [[ -L "$link" ]]; then
					srun rm -f "$link"
				fi
			done
		fi
	else
		if [[ "$LINK_CLI" -eq 1 ]]; then
			local name
			for name in crabbro crabbrod crabbro-plugin-host; do
				if [[ -e "${CLI_DIR}/${name}" ]]; then
					srun rm -f "${CLI_DIR}/${name}"
				fi
			done
			log "removed CLI binaries from ${CLI_DIR}"
		fi
	fi
}

next_steps() {
	cat <<'EOF'

Crabbro is installed. This script did not trust a certificate or change your proxy.

Next:
  crabbro daemon start
  crabbro mitm install-ca

Point a client at the proxy when you want to capture traffic:
  export HTTP_PROXY=http://localhost:23880 HTTPS_PROXY=http://localhost:23880
EOF
}

while [[ $# -gt 0 ]]; do
	case "$1" in
	--app-dir)
		[[ $# -ge 2 ]] || die "--app-dir needs a directory"
		APP_DIR="$2"
		APP_DIR_SET=1
		shift 2
		;;
	--prefix)
		[[ $# -ge 2 ]] || die "--prefix needs a directory"
		PREFIX="$2"
		shift 2
		;;
	--no-cli-link)
		LINK_CLI=0
		shift
		;;
	--no-restart)
		NO_RESTART=1
		shift
		;;
	--dry-run)
		DRY_RUN=1
		shift
		;;
	--uninstall)
		UNINSTALL=1
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		die "unknown argument: $1 (try --help)"
		;;
	esac
done

need_go
git_version
resolve_dirs

if [[ "$OS" == "Darwin" ]]; then
	parent="$(dirname "$APP_DIR")"
	if [[ -d "$APP_DIR" && ! -w "$APP_DIR" ]]; then
		SUDO="sudo"
	elif [[ ! -d "$APP_DIR" && ! -w "$parent" ]]; then
		SUDO="sudo"
	fi
	if [[ -n "${SUDO:-}" ]]; then
		log "note: ${APP_DIR} is not writable; install will use sudo for the copy only"
	fi
elif [[ -n "${CLI_DIR:-}" && -e "$CLI_DIR" && ! -w "$CLI_DIR" ]]; then
	SUDO="sudo"
	log "note: ${CLI_DIR} is not writable; install will use sudo for the copy only"
fi

record_running

if [[ "$UNINSTALL" -eq 1 ]]; then
	uninstall
	exit 0
fi

if [[ "$DRY_RUN" -eq 1 ]]; then
	stop_running
fi

if [[ "$OS" == "Darwin" ]]; then
	install_macos
else
	install_cli_only
fi

restart_running

if [[ "$DRY_RUN" -eq 0 ]]; then
	next_steps
fi
