#!/bin/sh
# Uninstall the per-user com.wxtodostudio.core LaunchAgent.
# Idempotent: succeeds when the agent is already absent. Data directory (app.db,
# config.json, logs, decrypted caches) is always left untouched.
set -eu

LABEL="com.wxtodostudio.core"
DRY_RUN=0
PLIST_DIR=""

usage() {
	cat <<EOF
Usage: $0 [options]

Unload and remove the per-user LaunchAgent "$LABEL".
User data under ~/Library/Application Support/wx-todo-studio is kept.

Options:
  --plist-dir DIR   LaunchAgents directory (default: ~/Library/LaunchAgents)
  --dry-run         Print planned actions without calling launchctl or
                    removing files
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
PLIST_DIR=$(make_abs "$PLIST_DIR")
PLIST_PATH="$PLIST_DIR/$LABEL.plist"

USER_UID=$(id -u)
DOMAIN="gui/$USER_UID"

if [ "$DRY_RUN" -eq 1 ]; then
	echo "[dry-run] would run: launchctl bootout $DOMAIN/$LABEL (if loaded)"
	if [ -f "$PLIST_PATH" ]; then
		echo "[dry-run] would remove: $PLIST_PATH"
	else
		echo "[dry-run] plist not present: $PLIST_PATH"
	fi
	echo "[dry-run] data directory left untouched"
	exit 0
fi

if [ "$USER_UID" = "0" ]; then
	echo "error: do not run as root; uninstall the LaunchAgent as the logged-in user" >&2
	exit 1
fi

LOADED=0
print_out=""
if print_out="$(launchctl print "$DOMAIN/$LABEL" 2>&1)"; then
	LOADED=1
else
	print_rc=$?
	case "$print_out" in
		*"Could not find service"*|*"No such process"*|*"service not found"*|*"not loaded"*)
			LOADED=0
			;;
		*)
			if [ "$print_rc" -eq 113 ] || [ "$print_rc" -eq 112 ]; then
				LOADED=0
			else
				echo "error: failed to query LaunchAgent $DOMAIN/$LABEL (launchctl exit $print_rc): $print_out" >&2
				exit 1
			fi
			;;
	esac
fi

if [ "$LOADED" -eq 1 ]; then
	if ! launchctl bootout "$DOMAIN/$LABEL"; then
		echo "error: failed to boot out $DOMAIN/$LABEL" >&2
		exit 1
	fi
	echo "Unloaded LaunchAgent $LABEL"
else
	echo "LaunchAgent $LABEL is not loaded"
fi

if [ -f "$PLIST_PATH" ]; then
	rm -f "$PLIST_PATH"
	echo "Removed $PLIST_PATH"
else
	echo "Plist already absent: $PLIST_PATH"
fi

echo "User data directory was left untouched"
