#!/bin/sh
# Install (or reinstall) com.wxtodostudio.core as a per-user macOS LaunchAgent.
#
# The daemon always runs as the logged-in user; this script never requires
# root and refuses to run the real install as root.
set -eu

LABEL="com.wxtodostudio.core"
SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd "$SCRIPT_DIR/../.." && pwd)
TEMPLATE="$SCRIPT_DIR/$LABEL.plist.tmpl"

DRY_RUN=0
BINARY=""
WX_HOME=""
PLIST_DIR=""
LOG_DIR=""

usage() {
	cat <<EOF
Usage: $0 [options]

Install or update the per-user LaunchAgent "$LABEL".

Options:
  --binary PATH     core-daemon binary (default: <repo>/core/bin/core-daemon)
  --home PATH       Data directory (default: \$WX_TODO_HOME or
                    ~/Library/Application Support/wx-todo-studio)
  --plist-dir DIR   LaunchAgents directory (default: ~/Library/LaunchAgents)
  --log-dir DIR     Log directory (default: <home>/logs)
  --dry-run         Render the plist and print planned actions without
                    writing files or calling launchctl
  -h, --help        Show this help
EOF
}

while [ "$#" -gt 0 ]; do
	case "$1" in
		--binary)
			[ "$#" -ge 2 ] || { echo "error: --binary requires a value" >&2; exit 2; }
			BINARY=$2
			shift 2
			;;
		--binary=*)
			BINARY=${1#*=}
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
		--plist-dir)
			[ "$#" -ge 2 ] || { echo "error: --plist-dir requires a value" >&2; exit 2; }
			PLIST_DIR=$2
			shift 2
			;;
		--plist-dir=*)
			PLIST_DIR=${1#*=}
			shift
			;;
		--log-dir)
			[ "$#" -ge 2 ] || { echo "error: --log-dir requires a value" >&2; exit 2; }
			LOG_DIR=$2
			shift 2
			;;
		--log-dir=*)
			LOG_DIR=${1#*=}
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

reject_newline() {
	case "$1" in
		*'
'*) return 1 ;;
	esac
	return 0
}

# Resolve defaults.
if [ -z "$WX_HOME" ]; then
	if [ -n "${WX_TODO_HOME:-}" ]; then
		WX_HOME=$WX_TODO_HOME
	else
		WX_HOME="$HOME/Library/Application Support/wx-todo-studio"
	fi
fi
if [ -z "$PLIST_DIR" ]; then
	PLIST_DIR="$HOME/Library/LaunchAgents"
fi
if [ -z "$LOG_DIR" ]; then
	LOG_DIR="$WX_HOME/logs"
fi
if [ -z "$BINARY" ]; then
	BINARY="$REPO_ROOT/core/bin/core-daemon"
fi

BINARY=$(make_abs "$BINARY")
WX_HOME=$(make_abs "$WX_HOME")
PLIST_DIR=$(make_abs "$PLIST_DIR")
LOG_DIR=$(make_abs "$LOG_DIR")
PLIST_PATH="$PLIST_DIR/$LABEL.plist"

for pair in "binary:$BINARY" "home:$WX_HOME" "plist-dir:$PLIST_DIR" "log-dir:$LOG_DIR"; do
	name=${pair%%:*}
	value=${pair#*:}
	if [ -z "$value" ]; then
		echo "error: $name path must not be empty" >&2
		exit 2
	fi
	if ! reject_newline "$value"; then
		echo "error: $name path must not contain newlines" >&2
		exit 2
	fi
done

if [ ! -f "$TEMPLATE" ]; then
	echo "error: plist template not found: $TEMPLATE" >&2
	exit 1
fi

USER_UID=$(id -u)
DOMAIN="gui/$USER_UID"

if [ "$DRY_RUN" -eq 0 ]; then
	if [ "$USER_UID" = "0" ]; then
		echo "error: do not run as root; install the LaunchAgent as the logged-in user" >&2
		exit 1
	fi
	if [ ! -x "$BINARY" ]; then
		echo "error: core-daemon binary not found or not executable: $BINARY" >&2
		echo "hint: build it first with 'make build-core'" >&2
		exit 1
	fi
fi

xml_escape() {
	printf '%s' "$1" | sed \
		-e 's/&/\&amp;/g' \
		-e 's/</\&lt;/g' \
		-e 's/>/\&gt;/g' \
		-e 's/"/\&quot;/g' \
		-e "s/'/\&apos;/g"
}

# replace_all STRING TOKEN VALUE — literal replacement via POSIX parameter
# expansion so paths containing &, /, \, spaces or quotes are never mangled.
replace_all() {
	ra_rest=$1
	ra_out=""
	while :; do
		case "$ra_rest" in
			*"$2"*)
				ra_out="${ra_out}${ra_rest%%"$2"*}${3}"
				ra_rest=${ra_rest#*"$2"}
				;;
			*)
				break
				;;
		esac
	done
	printf '%s%s' "$ra_out" "$ra_rest"
}

XML_LABEL=$(xml_escape "$LABEL")
XML_BINARY=$(xml_escape "$BINARY")
XML_HOME=$(xml_escape "$HOME")
XML_WX_HOME=$(xml_escape "$WX_HOME")
XML_LOG_DIR=$(xml_escape "$LOG_DIR")

render_plist() {
	while IFS= read -r line || [ -n "$line" ]; do
		line=$(replace_all "$line" "{{LABEL}}" "$XML_LABEL")
		line=$(replace_all "$line" "{{BINARY_PATH}}" "$XML_BINARY")
		line=$(replace_all "$line" "{{WX_TODO_HOME}}" "$XML_WX_HOME")
		line=$(replace_all "$line" "{{LOG_DIR}}" "$XML_LOG_DIR")
		line=$(replace_all "$line" "{{HOME}}" "$XML_HOME")
		printf '%s\n' "$line"
	done < "$TEMPLATE"
}

if [ "$DRY_RUN" -eq 1 ]; then
	echo "[dry-run] label: $LABEL"
	echo "[dry-run] binary: $BINARY"
	echo "[dry-run] WX_TODO_HOME: $WX_HOME"
	echo "[dry-run] plist path: $PLIST_PATH"
	echo "[dry-run] log dir: $LOG_DIR"
	echo "[dry-run] would create directories: $PLIST_DIR $WX_HOME $LOG_DIR"
	echo "--- rendered plist begin ---"
	render_plist
	echo "--- rendered plist end ---"
	echo "[dry-run] would run: launchctl bootout $DOMAIN/$LABEL (only if currently loaded)"
	echo "[dry-run] would run: launchctl bootstrap $DOMAIN $PLIST_PATH"
	echo "[dry-run] would run: launchctl enable $DOMAIN/$LABEL"
	echo "[dry-run] no files were written"
	exit 0
fi

mkdir -p "$PLIST_DIR" "$WX_HOME" "$LOG_DIR"

TMP_PLIST=""
BACKUP_PLIST=""
HAD_PREVIOUS_PLIST=0
cleanup() {
	if [ -n "$TMP_PLIST" ] && [ -e "$TMP_PLIST" ]; then
		rm -f "$TMP_PLIST"
	fi
	if [ -n "$BACKUP_PLIST" ] && [ -e "$BACKUP_PLIST" ]; then
		rm -f "$BACKUP_PLIST"
	fi
}
trap cleanup EXIT

TMP_PLIST=$(mktemp "$PLIST_DIR/.$LABEL.XXXXXX")
render_plist > "$TMP_PLIST"
chmod 0644 "$TMP_PLIST"

if command -v plutil >/dev/null 2>&1; then
	if ! plutil -lint "$TMP_PLIST" >/dev/null; then
		echo "error: rendered plist failed plutil -lint" >&2
		exit 1
	fi
fi

if [ -f "$PLIST_PATH" ]; then
	BACKUP_PLIST=$(mktemp "$PLIST_DIR/.$LABEL.backup.XXXXXX")
	if ! cp "$PLIST_PATH" "$BACKUP_PLIST"; then
		echo "error: failed to back up existing plist: $PLIST_PATH" >&2
		exit 1
	fi
	HAD_PREVIOUS_PLIST=1
fi

mv -f "$TMP_PLIST" "$PLIST_PATH"
TMP_PLIST=""
chmod 0644 "$PLIST_PATH"

if launchctl print "$DOMAIN/$LABEL" >/dev/null 2>&1; then
	echo "LaunchAgent $LABEL already loaded; booting out before reinstall"
	if ! launchctl bootout "$DOMAIN/$LABEL"; then
		if launchctl print "$DOMAIN/$LABEL" >/dev/null 2>&1; then
			echo "error: failed to boot out existing LaunchAgent $DOMAIN/$LABEL" >&2
			if [ "$HAD_PREVIOUS_PLIST" -eq 1 ]; then
				if cp "$BACKUP_PLIST" "$PLIST_PATH"; then
					chmod 0644 "$PLIST_PATH"
					echo "restored previous plist: $PLIST_PATH" >&2
				fi
			else
				rm -f "$PLIST_PATH"
			fi
			exit 1
		fi
	fi

	# launchd can report the job as gone slightly before it accepts a new
	# bootstrap; poll briefly (up to ~3s) to avoid transient EIO/exit 5.
	wait_i=0
	while launchctl print "$DOMAIN/$LABEL" >/dev/null 2>&1; do
		if [ "$wait_i" -ge 30 ]; then
			echo "warning: $DOMAIN/$LABEL still reported loaded after wait; attempting bootstrap" >&2
			break
		fi
		sleep 0.1
		wait_i=$((wait_i + 1))
	done
fi

if ! launchctl bootstrap "$DOMAIN" "$PLIST_PATH"; then
	echo "error: failed to bootstrap $DOMAIN with $PLIST_PATH" >&2
	if [ "$HAD_PREVIOUS_PLIST" -eq 1 ]; then
		if ! cp "$BACKUP_PLIST" "$PLIST_PATH"; then
			echo "error: failed to restore previous plist: $PLIST_PATH" >&2
			exit 1
		fi
		chmod 0644 "$PLIST_PATH"
		echo "restored previous plist: $PLIST_PATH" >&2
		if launchctl bootstrap "$DOMAIN" "$PLIST_PATH"; then
			launchctl enable "$DOMAIN/$LABEL" >/dev/null 2>&1 || true
			echo "re-bootstrapped previous LaunchAgent $LABEL" >&2
		else
			echo "error: failed to re-bootstrap previous LaunchAgent $LABEL" >&2
		fi
	else
		rm -f "$PLIST_PATH"
		echo "removed failed plist: $PLIST_PATH" >&2
	fi
	exit 1
fi

launchctl enable "$DOMAIN/$LABEL" >/dev/null 2>&1 || true

echo "Installed LaunchAgent $LABEL"
echo "  plist:  $PLIST_PATH"
echo "  binary: $BINARY"
echo "  logs:   $LOG_DIR"
echo "Verify with: launchctl print $DOMAIN/$LABEL"
