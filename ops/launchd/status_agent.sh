#!/bin/sh
# Report the status of the per-user com.wxtodostudio.core LaunchAgent and its
# core.sock. Read-only: never mutates launchd state or files.
set -eu

LABEL="com.wxtodostudio.core"
DRY_RUN=0
PLIST_DIR=""
WX_HOME=""

usage() {
	cat <<EOF
Usage: $0 [options]

Show plist, LaunchAgent, and core.sock status for "$LABEL".

Options:
  --plist-dir DIR   LaunchAgents directory (default: ~/Library/LaunchAgents)
  --home PATH       Data directory (default: \$WX_TODO_HOME or
                    ~/Library/Application Support/wx-todo-studio)
  --dry-run         Print resolved paths and what would be queried without
                    calling launchctl
  -h, --help        Show this help
EOF
}

while [ "$#" -gt 0 ]; do
	case "$1" in
		--plist-dir)
			[ "$#" -ge 2 ] || { echo "error: --plist-dir requires a value" >&2; exit 2; }
			PLIST_DIR=$2
			shift 2
			;;
		--plist-dir=*)
			PLIST_DIR=${1#*=}
			shift
			;;
		--home)
			[ "$#" -ge 2 ] || { echo "error: --home requires a value" >&2; exit 2; }
			WX_HOME=$2
			shift 2
			;;
		--home=*)
			WX_HOME=${1#*=}
			shift
			;;
		--dry-run)
			DRY_RUN=1
			shift
			;;
		-h|--help)
			usage
			exit 0
			;;
		*)
			echo "error: unknown argument: $1" >&2
			usage >&2
			exit 2
			;;
	esac
done

make_abs() {
	case "$1" in
		/*) printf '%s' "$1" ;;
		*) printf '%s/%s' "$(pwd)" "$1" ;;
	esac
}

if [ -z "$PLIST_DIR" ]; then
	PLIST_DIR="$HOME/Library/LaunchAgents"
fi
if [ -z "$WX_HOME" ]; then
	if [ -n "${WX_TODO_HOME:-}" ]; then
		WX_HOME=$WX_TODO_HOME
	else
		WX_HOME="$HOME/Library/Application Support/wx-todo-studio"
	fi
fi
PLIST_DIR=$(make_abs "$PLIST_DIR")
WX_HOME=$(make_abs "$WX_HOME")
PLIST_PATH="$PLIST_DIR/$LABEL.plist"
SOCKET_PATH="$WX_HOME/core.sock"
USER_UID=$(id -u)
DOMAIN="gui/$USER_UID"

socket_mode() {
	if [ "$(uname -s)" = "Darwin" ]; then
		stat -f '%Lp' "$1" 2>/dev/null || printf 'unknown'
	else
		stat -c '%a' "$1" 2>/dev/null || printf 'unknown'
	fi
}

echo "LaunchAgent label: $LABEL"
if [ -f "$PLIST_PATH" ]; then
	echo "plist:  $PLIST_PATH (present)"
else
	echo "plist:  $PLIST_PATH (missing)"
fi

if [ -S "$SOCKET_PATH" ]; then
	mode=$(socket_mode "$SOCKET_PATH")
	echo "socket: $SOCKET_PATH (present, mode $mode)"
	if [ "$mode" != "600" ]; then
		echo "warning: socket mode is $mode, expected 600"
	fi
elif [ -e "$SOCKET_PATH" ]; then
	echo "socket: $SOCKET_PATH (present but NOT a socket)"
else
	echo "socket: $SOCKET_PATH (missing)"
fi

if [ "$DRY_RUN" -eq 1 ]; then
	echo "[dry-run] would run: launchctl print $DOMAIN/$LABEL"
	exit 0
fi

if status_output=$(launchctl print "$DOMAIN/$LABEL" 2>/dev/null); then
	echo "agent:  loaded"
	printf '%s\n' "$status_output" | awk '
		/^[[:space:]]*state = / { sub(/^[[:space:]]*state = /, ""); print "  state: " $0 }
		/^[[:space:]]*pid = / { sub(/^[[:space:]]*pid = /, ""); print "  pid: " $0 }
		/^[[:space:]]*last exit code = / { sub(/^[[:space:]]*last exit code = /, ""); print "  last exit code: " $0 }
	'
	exit 0
fi

echo "agent:  not loaded"
exit 1
