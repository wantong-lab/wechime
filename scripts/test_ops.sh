#!/usr/bin/env bash
# Hermetic tests for ops/launchd scripts and ops/mcp/setup_mcp_clients.py.
# Never touches real ~/Library/LaunchAgents, launchctl, or user config files:
# every invocation uses temp directories, --dry-run, or a fake launchctl.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
TMP_BASE="${TMPDIR:-/tmp}"
TMP_BASE="${TMP_BASE%/}"
TMP_ROOT="$(mktemp -d "$TMP_BASE/wx-todo-ops-test.XXXXXX")"
trap 'rm -rf "$TMP_ROOT"' EXIT INT TERM

PASS=0
pass() {
	PASS=$((PASS + 1))
	printf 'ok %d - %s\n' "$PASS" "$1"
}
fail() {
	printf 'FAIL: %s\n' "$1" >&2
	exit 1
}
assert_contains() {
	local haystack="$1" needle="$2" label="$3"
	case "$haystack" in
		*"$needle"*) ;;
		*) fail "$label: expected output to contain [$needle]; got:\n$haystack" ;;
	esac
}
assert_not_contains() {
	local haystack="$1" needle="$2" label="$3"
	case "$haystack" in
		*"$needle"*) fail "$label: output must NOT contain [$needle]; got:\n$haystack" ;;
	esac
}
assert_eq() {
	local got="$1" want="$2" label="$3"
	[ "$got" = "$want" ] || fail "$label: got [$got], want [$want]"
}
sha256_file() {
	shasum -a 256 "$1" | awk '{print $1}'
}

INSTALL="$REPO_ROOT/ops/launchd/install_agent.sh"
UNINSTALL="$REPO_ROOT/ops/launchd/uninstall_agent.sh"
STATUS="$REPO_ROOT/ops/launchd/status_agent.sh"
TEMPLATE="$REPO_ROOT/ops/launchd/com.wxtodostudio.core.plist.tmpl"
SETUP="$REPO_ROOT/ops/mcp/setup_mcp_clients.py"
USER_UID="$(id -u)"

# ---------------------------------------------------------------------------
# 1. Syntax and permission checks
# ---------------------------------------------------------------------------
for f in "$REPO_ROOT"/ops/launchd/*.sh; do
	bash -n "$f" || fail "bash -n $f"
	sh -n "$f" || fail "sh -n $f"
	if command -v zsh >/dev/null 2>&1; then
		zsh -n "$f" || fail "zsh -n $f"
	fi
done
for f in "$REPO_ROOT"/scripts/*.sh; do
	bash -n "$f" || fail "bash -n $f"
done
python3 -c 'import sys; compile(open(sys.argv[1], encoding="utf-8").read(), sys.argv[1], "exec")' "$SETUP" || fail "python compile $SETUP"
for f in "$INSTALL" "$UNINSTALL" "$STATUS" "$SETUP" "$REPO_ROOT/scripts/e2e_verify.sh"; do
	[ -x "$f" ] || fail "expected executable bit on $f"
done
[ -f "$TEMPLATE" ] || fail "missing plist template"
pass "shell/python syntax and executable bits"

# ---------------------------------------------------------------------------
# 2. install_agent.sh --dry-run with hostile paths (spaces, &, <, quotes)
# ---------------------------------------------------------------------------
SPECIAL_HOME="$TMP_ROOT/wx home & <stuff> 'quoted' \"dq\""
SPECIAL_BIN="$TMP_ROOT/bin dir & tools/core-daemon"
SPECIAL_PLIST_DIR="$TMP_ROOT/Launch & Agents"
SPECIAL_LOG_DIR="$TMP_ROOT/log dir & <out>"

DRY_OUT="$("$INSTALL" --dry-run --binary "$SPECIAL_BIN" --home "$SPECIAL_HOME" \
	--plist-dir "$SPECIAL_PLIST_DIR" --log-dir "$SPECIAL_LOG_DIR" 2>&1)" \
	|| fail "install --dry-run exited non-zero: $DRY_OUT"

assert_contains "$DRY_OUT" "[dry-run] label: com.wxtodostudio.core" "install dry-run"
assert_contains "$DRY_OUT" "launchctl bootstrap gui/$USER_UID" "install dry-run bootstrap domain"
assert_contains "$DRY_OUT" "launchctl bootout gui/$USER_UID/com.wxtodostudio.core" "install dry-run bootout"
assert_contains "$DRY_OUT" "launchctl enable gui/$USER_UID/com.wxtodostudio.core" "install dry-run enable"
assert_contains "$DRY_OUT" "no files were written" "install dry-run"
assert_contains "$DRY_OUT" "&amp;" "install dry-run xml escape amp"
assert_contains "$DRY_OUT" "&lt;stuff&gt;" "install dry-run xml escape angle"
assert_contains "$DRY_OUT" "&apos;quoted&apos;" "install dry-run xml escape apos"
assert_contains "$DRY_OUT" "&quot;dq&quot;" "install dry-run xml escape quote"
[ ! -e "$SPECIAL_PLIST_DIR" ] || fail "dry-run created plist dir: $SPECIAL_PLIST_DIR"
[ ! -e "$SPECIAL_HOME" ] || fail "dry-run created home dir: $SPECIAL_HOME"
[ ! -e "$SPECIAL_LOG_DIR" ] || fail "dry-run created log dir: $SPECIAL_LOG_DIR"

RENDERED="$TMP_ROOT/rendered.plist"
awk '/^--- rendered plist begin ---$/{flag=1;next}/^--- rendered plist end ---$/{flag=0}flag' \
	<<<"$DRY_OUT" > "$RENDERED"
[ -s "$RENDERED" ] || fail "dry-run did not render plist"
plutil -lint "$RENDERED" >/dev/null || fail "rendered plist failed plutil -lint"
assert_not_contains "$(cat "$RENDERED")" "<stuff>" "rendered plist unescaped xml"
assert_contains "$(cat "$RENDERED")" "&amp; tools/core-daemon" "rendered plist escaped binary path"
for key in RunAtLoad KeepAlive ProcessType StandardOutPath StandardErrorPath; do
	assert_contains "$(cat "$RENDERED")" "$key" "rendered plist key $key"
done
assert_eq "$(plutil -extract ProcessType raw -o - "$RENDERED")" "Standard" "rendered plist ProcessType"
assert_not_contains "$(cat "$RENDERED")" "LowPriorityIO" "rendered plist LowPriorityIO absent"
assert_not_contains "$(cat "$RENDERED")" "<string>Background</string>" "rendered plist ProcessType not Background"
assert_not_contains "$(cat "$RENDERED")" "{{" "rendered plist has unsubstituted tokens"
pass "install_agent.sh --dry-run renders valid XML-escaped plist with zero side effects"

# ---------------------------------------------------------------------------
# 3. Fake launchctl + real install/status/uninstall against temp dirs
# ---------------------------------------------------------------------------
FAKEBIN="$TMP_ROOT/fakebin"
mkdir -p "$FAKEBIN"
export FAKE_LAUNCHCTL_LOG="$TMP_ROOT/launchctl.log"
export FAKE_LAUNCHCTL_STATE="$TMP_ROOT/launchctl.loaded"
cat > "$FAKEBIN/launchctl" <<'FAKE_EOF'
#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_LAUNCHCTL_LOG"
cmd=${1:-}
case "$cmd" in
	print)
		if [ -n "${FAKE_LAUNCHCTL_PRINT_ERROR:-}" ]; then
			printf '%s\n' "$FAKE_LAUNCHCTL_PRINT_ERROR" >&2
			exit "${FAKE_LAUNCHCTL_PRINT_ERROR_RC:-1}"
		fi
		if [ -f "$FAKE_LAUNCHCTL_STATE" ]; then
			cat <<'STATUS_EOF'
gui/501/com.wxtodostudio.core = {
	state = running
	program = /tmp/fake/core-daemon
	pid = 4321
	last exit code = 0
}
STATUS_EOF
			exit 0
		fi
		if [ -n "${FAKE_LAUNCHCTL_LINGER_FILE:-}" ] && [ -f "$FAKE_LAUNCHCTL_LINGER_FILE" ]; then
			remaining=$(cat "$FAKE_LAUNCHCTL_LINGER_FILE" 2>/dev/null || echo 0)
			if [ "${remaining:-0}" -gt 0 ] 2>/dev/null; then
				printf '%s\n' "$((remaining - 1))" > "$FAKE_LAUNCHCTL_LINGER_FILE"
				cat <<'STATUS_EOF'
gui/501/com.wxtodostudio.core = {
	state = exiting
}
STATUS_EOF
				exit 0
			fi
		fi
		echo "Could not find service" >&2
		exit 113
		;;
	bootout)
		rm -f "$FAKE_LAUNCHCTL_STATE"
		if [ -n "${FAKE_LAUNCHCTL_LINGER_FILE:-}" ] && [ -n "${FAKE_LAUNCHCTL_LINGER_COUNT:-}" ]; then
			printf '%s\n' "$FAKE_LAUNCHCTL_LINGER_COUNT" > "$FAKE_LAUNCHCTL_LINGER_FILE"
		fi
		exit 0
		;;
	bootstrap)
		if [ -n "${FAKE_LAUNCHCTL_FAIL_BOOTSTRAP_ONCE:-}" ] && [ -f "$FAKE_LAUNCHCTL_FAIL_BOOTSTRAP_ONCE" ]; then
			rm -f "$FAKE_LAUNCHCTL_FAIL_BOOTSTRAP_ONCE"
			echo "Bootstrap failed: 5: Input/output error" >&2
			exit 5
		fi
		: > "$FAKE_LAUNCHCTL_STATE"
		exit 0
		;;
	enable)
		exit 0
		;;
	*)
		exit 0
		;;
esac
FAKE_EOF
chmod +x "$FAKEBIN/launchctl"

REAL_HOME="$TMP_ROOT/user home"
REAL_PLIST_DIR="$TMP_ROOT/Launch Agents"
REAL_BIN_DIR="$TMP_ROOT/bin dir"
mkdir -p "$REAL_BIN_DIR"
printf '#!/bin/sh\nexit 0\n' > "$REAL_BIN_DIR/core-daemon"
chmod +x "$REAL_BIN_DIR/core-daemon"
PLIST_PATH="$REAL_PLIST_DIR/com.wxtodostudio.core.plist"

INSTALL_OUT="$(PATH="$FAKEBIN:$PATH" "$INSTALL" --binary "$REAL_BIN_DIR/core-daemon" \
	--home "$REAL_HOME" --plist-dir "$REAL_PLIST_DIR" 2>&1)" \
	|| fail "real install failed: $INSTALL_OUT"
assert_contains "$INSTALL_OUT" "Installed LaunchAgent com.wxtodostudio.core" "install"
[ -f "$PLIST_PATH" ] || fail "install did not write plist: $PLIST_PATH"
plutil -lint "$PLIST_PATH" >/dev/null || fail "installed plist failed plutil -lint"
assert_eq "$(plutil -extract ProgramArguments.0 raw -o - "$PLIST_PATH")" "$REAL_BIN_DIR/core-daemon" "plist binary path"
assert_eq "$(plutil -extract EnvironmentVariables.WX_TODO_HOME raw -o - "$PLIST_PATH")" "$REAL_HOME" "plist WX_TODO_HOME"
assert_eq "$(plutil -extract EnvironmentVariables.HOME raw -o - "$PLIST_PATH")" "$HOME" "plist HOME"
assert_eq "$(plutil -extract RunAtLoad raw -o - "$PLIST_PATH")" "true" "plist RunAtLoad"
assert_eq "$(plutil -extract KeepAlive raw -o - "$PLIST_PATH")" "true" "plist KeepAlive"
assert_eq "$(plutil -extract ProcessType raw -o - "$PLIST_PATH")" "Standard" "plist ProcessType"
assert_not_contains "$(cat "$PLIST_PATH")" "LowPriorityIO" "installed plist LowPriorityIO absent"
assert_eq "$(plutil -extract StandardOutPath raw -o - "$PLIST_PATH")" "$REAL_HOME/logs/core.stdout.log" "plist stdout log"
assert_eq "$(plutil -extract StandardErrorPath raw -o - "$PLIST_PATH")" "$REAL_HOME/logs/core.stderr.log" "plist stderr log"
[ -d "$REAL_HOME/logs" ] || fail "install did not create log directory"
assert_contains "$(cat "$FAKE_LAUNCHCTL_LOG")" "bootstrap gui/$USER_UID $PLIST_PATH" "launchctl bootstrap call"
assert_contains "$INSTALL_OUT" "Installed LaunchAgent" "install output"
if find "$REAL_PLIST_DIR" -name '.com.wxtodostudio.core.*' | grep -q .; then
	fail "install left temp plist files behind"
fi

# Reinstall must boot out the loaded agent first and remain idempotent.
INSTALL_OUT2="$(PATH="$FAKEBIN:$PATH" "$INSTALL" --binary "$REAL_BIN_DIR/core-daemon" \
	--home "$REAL_HOME" --plist-dir "$REAL_PLIST_DIR" 2>&1)" \
	|| fail "second install failed: $INSTALL_OUT2"
assert_contains "$INSTALL_OUT2" "already loaded; booting out" "reinstall bootout"
assert_contains "$(cat "$FAKE_LAUNCHCTL_LOG")" "bootout gui/$USER_UID/com.wxtodostudio.core" "bootout call"
plutil -lint "$PLIST_PATH" >/dev/null || fail "reinstalled plist failed plutil -lint"
pass "install_agent.sh writes valid plist and bootstraps idempotently via fake launchctl"

# ---------------------------------------------------------------------------
# 4. status_agent.sh
# ---------------------------------------------------------------------------
STATUS_OUT="$(PATH="$FAKEBIN:$PATH" "$STATUS" --plist-dir "$REAL_PLIST_DIR" --home "$REAL_HOME" 2>&1)" \
	|| fail "status failed while loaded: $STATUS_OUT"
assert_contains "$STATUS_OUT" "plist:  $PLIST_PATH (present)" "status plist"
assert_contains "$STATUS_OUT" "socket: $REAL_HOME/core.sock (missing)" "status socket missing"
assert_contains "$STATUS_OUT" "agent:  loaded" "status loaded"
assert_contains "$STATUS_OUT" "state: running" "status state"
assert_contains "$STATUS_OUT" "pid: 4321" "status pid"

# Socket mode checks using a real AF_UNIX socket file in the temp home.
python3 - "$REAL_HOME/core.sock" <<'PY'
import os, socket, sys
path = sys.argv[1]
sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
sock.bind(path)
os.chmod(path, 0o600)
sock.close()
PY
STATUS_SOCK="$(PATH="$FAKEBIN:$PATH" "$STATUS" --plist-dir "$REAL_PLIST_DIR" --home "$REAL_HOME" 2>&1)" \
	|| fail "status failed with socket 0600: $STATUS_SOCK"
assert_contains "$STATUS_SOCK" "socket: $REAL_HOME/core.sock (present, mode 600)" "status socket 0600"
assert_not_contains "$STATUS_SOCK" "warning:" "status socket 0600 warning"
chmod 0644 "$REAL_HOME/core.sock"
STATUS_BAD="$(PATH="$FAKEBIN:$PATH" "$STATUS" --plist-dir "$REAL_PLIST_DIR" --home "$REAL_HOME" 2>&1)" \
	|| fail "status failed with socket 0644: $STATUS_BAD"
assert_contains "$STATUS_BAD" "mode 644" "status socket 644"
assert_contains "$STATUS_BAD" "warning: socket mode is 644, expected 600" "status socket warning"
rm -f "$REAL_HOME/core.sock"

STATUS_DRY="$("$STATUS" --dry-run --plist-dir "$TMP_ROOT/empty launch agents" --home "$REAL_HOME" 2>&1)" \
	|| fail "status --dry-run failed: $STATUS_DRY"
assert_contains "$STATUS_DRY" "[dry-run] would run: launchctl print gui/$USER_UID/com.wxtodostudio.core" "status dry-run"
assert_contains "$STATUS_DRY" "(missing)" "status dry-run missing plist"

rm -f "$FAKE_LAUNCHCTL_STATE"
set +e
STATUS_UNLOADED="$(PATH="$FAKEBIN:$PATH" "$STATUS" --plist-dir "$REAL_PLIST_DIR" --home "$REAL_HOME" 2>&1)"
STATUS_RC=$?
set -e
[ "$STATUS_RC" -ne 0 ] || fail "status should exit non-zero when agent not loaded"
assert_contains "$STATUS_UNLOADED" "agent:  not loaded" "status not loaded"
pass "status_agent.sh reports plist, socket mode, and launchctl state accurately"

# ---------------------------------------------------------------------------
# 5. uninstall_agent.sh
# ---------------------------------------------------------------------------
# Make the fake agent loaded again for uninstall.
: > "$FAKE_LAUNCHCTL_STATE"
printf 'keep me\n' > "$REAL_HOME/user-data.txt"

UNINSTALL_DRY="$("$UNINSTALL" --dry-run --plist-dir "$REAL_PLIST_DIR" 2>&1)" \
	|| fail "uninstall --dry-run failed: $UNINSTALL_DRY"
assert_contains "$UNINSTALL_DRY" "[dry-run] would run: launchctl bootout gui/$USER_UID/com.wxtodostudio.core" "uninstall dry-run bootout"
assert_contains "$UNINSTALL_DRY" "[dry-run] would remove: $PLIST_PATH" "uninstall dry-run remove"
[ -f "$PLIST_PATH" ] || fail "uninstall --dry-run removed plist"
[ -f "$FAKE_LAUNCHCTL_STATE" ] || fail "uninstall --dry-run unloaded agent"

UNINSTALL_OUT="$(PATH="$FAKEBIN:$PATH" "$UNINSTALL" --plist-dir "$REAL_PLIST_DIR" 2>&1)" \
	|| fail "uninstall failed: $UNINSTALL_OUT"
assert_contains "$UNINSTALL_OUT" "Unloaded LaunchAgent com.wxtodostudio.core" "uninstall unload"
assert_contains "$UNINSTALL_OUT" "Removed $PLIST_PATH" "uninstall removed"
[ ! -e "$PLIST_PATH" ] || fail "uninstall left plist behind"
[ ! -e "$FAKE_LAUNCHCTL_STATE" ] || fail "uninstall did not boot out agent"
[ -f "$REAL_HOME/user-data.txt" ] || fail "uninstall removed user data"
assert_eq "$(cat "$REAL_HOME/user-data.txt")" "keep me" "user data intact"

UNINSTALL_OUT2="$(PATH="$FAKEBIN:$PATH" "$UNINSTALL" --plist-dir "$REAL_PLIST_DIR" 2>&1)" \
	|| fail "second uninstall failed: $UNINSTALL_OUT2"
assert_contains "$UNINSTALL_OUT2" "not loaded" "uninstall idempotent not loaded"
assert_contains "$UNINSTALL_OUT2" "already absent" "uninstall idempotent absent"
pass "uninstall_agent.sh is idempotent, removes plist, preserves user data"

# ---------------------------------------------------------------------------
# 6. setup_mcp_clients.py
# ---------------------------------------------------------------------------
USER_HOME="$TMP_ROOT/user .config home"
mkdir -p "$USER_HOME/.codex" "$USER_HOME/.gemini/config"
CLAUDE_CFG="$USER_HOME/.claude.json"
CODEX_CFG="$USER_HOME/.codex/config.toml"
ANTI_CFG="$USER_HOME/.gemini/config/mcp_config.json"

cat > "$CLAUDE_CFG" <<'JSON_EOF'
{
  "theme": "dark",
  "unrelated": {"keep": true},
  "mcpServers": {
    "other-server": {"command": "/bin/echo", "args": ["hi"]}
  }
}
JSON_EOF

cat > "$CODEX_CFG" <<'TOML_EOF'
# user comment
model = "gpt-5"

notes = """
[mcp_servers.fake]
this is inside a multiline string, not a table header
"""

[mcp_servers.other]
command = "/usr/bin/other"
args = ["--flag"]

# profile section must survive
[profiles.default]
approval_policy = "on-request"
TOML_EOF

cat > "$ANTI_CFG" <<'JSON_EOF'
{
  "ui": {"theme": "dark"},
  "mcpServers": {
    "keep-me": {"command": "/bin/true", "args": []}
  }
}
JSON_EOF

ORIG_DIR="$TMP_ROOT/orig"
mkdir -p "$ORIG_DIR"
cp "$CLAUDE_CFG" "$ORIG_DIR/claude.json"
cp "$CODEX_CFG" "$ORIG_DIR/config.toml"
cp "$ANTI_CFG" "$ORIG_DIR/mcp_config.json"

MCP_CMD="$TMP_ROOT/My Tools & Apps/wx-todo-mcp"
WX_HOME_ARG="$TMP_ROOT/wx home custom"
SETUP_ARGS=(--user-home "$USER_HOME" --command "$MCP_CMD" --env "WX_TODO_HOME=$WX_HOME_ARG" --env "EXTRA_FLAG=a=b")

# Dry-run: no files, no backups, no new directories.
SETUP_DRY_OUT="$(python3 "$SETUP" "${SETUP_ARGS[@]}" --dry-run 2>&1)" \
	|| fail "setup --dry-run failed: $SETUP_DRY_OUT"
assert_contains "$SETUP_DRY_OUT" "[dry-run] [claude] $CLAUDE_CFG: would_update" "setup dry-run claude"
assert_contains "$SETUP_DRY_OUT" "[dry-run] [codex] $CODEX_CFG: would_update" "setup dry-run codex"
assert_contains "$SETUP_DRY_OUT" "[dry-run] [antigravity] $ANTI_CFG: would_update" "setup dry-run antigravity"
cmp -s "$CLAUDE_CFG" "$ORIG_DIR/claude.json" || fail "setup dry-run modified claude config"
cmp -s "$CODEX_CFG" "$ORIG_DIR/config.toml" || fail "setup dry-run modified codex config"
cmp -s "$ANTI_CFG" "$ORIG_DIR/mcp_config.json" || fail "setup dry-run modified antigravity config"
if find "$USER_HOME" -type f -name '*.bak-*' | grep -q .; then
	fail "setup dry-run created backup files"
fi

# Actual registration.
SETUP_OUT="$(python3 "$SETUP" "${SETUP_ARGS[@]}" 2>&1)" || fail "setup failed: $SETUP_OUT"
assert_contains "$SETUP_OUT" "[claude] $CLAUDE_CFG: updated (backup:" "setup claude update"
assert_contains "$SETUP_OUT" "[codex] $CODEX_CFG: updated (backup:" "setup codex update"
assert_contains "$SETUP_OUT" "[antigravity] $ANTI_CFG: updated (backup:" "setup antigravity update"

python3 - "$CLAUDE_CFG" "$ORIG_DIR/claude.json" "$MCP_CMD" "$WX_HOME_ARG" <<'PY'
import json, sys
path, orig_path, cmd, wx_home = sys.argv[1:]
data = json.load(open(path, encoding="utf-8"))
orig = json.load(open(orig_path, encoding="utf-8"))
assert data["theme"] == "dark"
assert data["unrelated"] == {"keep": True}
assert data["mcpServers"]["other-server"] == orig["mcpServers"]["other-server"]
entry = data["mcpServers"]["wx-todo-studio"]
assert entry["type"] == "stdio"
assert entry["command"] == cmd
assert entry["args"] == []
assert entry["env"] == {"WX_TODO_HOME": wx_home, "EXTRA_FLAG": "a=b"}
PY

python3 - "$ANTI_CFG" "$ORIG_DIR/mcp_config.json" "$MCP_CMD" "$WX_HOME_ARG" <<'PY'
import json, sys
path, orig_path, cmd, wx_home = sys.argv[1:]
data = json.load(open(path, encoding="utf-8"))
orig = json.load(open(orig_path, encoding="utf-8"))
assert data["ui"] == {"theme": "dark"}
assert data["mcpServers"]["keep-me"] == orig["mcpServers"]["keep-me"]
entry = data["mcpServers"]["wx-todo-studio"]
assert "type" not in entry
assert entry["command"] == cmd
assert entry["args"] == []
assert entry["env"] == {"WX_TODO_HOME": wx_home, "EXTRA_FLAG": "a=b"}
PY

python3 - "$CODEX_CFG" "$ORIG_DIR/config.toml" "$MCP_CMD" "$WX_HOME_ARG" <<'PY'
import sys
try:
    import tomllib
except ImportError:
    tomllib = None
path, orig_path, cmd, wx_home = sys.argv[1:]
text = open(path, encoding="utf-8").read()
if tomllib:
    data = tomllib.loads(text)
    orig = tomllib.loads(open(orig_path, encoding="utf-8").read())
    assert data["model"] == "gpt-5"
    assert data["profiles"]["default"]["approval_policy"] == "on-request"
    assert data["notes"] == orig["notes"]
    assert data["mcp_servers"]["other"] == orig["mcp_servers"]["other"]
    assert "fake" not in data["mcp_servers"]
    entry = data["mcp_servers"]["wx-todo-studio"]
    assert entry["command"] == cmd
    assert entry["args"] == []
    assert entry["env"] == {"WX_TODO_HOME": wx_home, "EXTRA_FLAG": "a=b"}
else:
    assert "[mcp_servers.wx-todo-studio]" in text
    assert "[mcp_servers.wx-todo-studio.env]" in text
    assert f"command = {__import__('json').dumps(cmd)}" in text
    assert "[mcp_servers.other]" in text
    assert "fake" in text
PY
grep -q '^# user comment$' "$CODEX_CFG" || fail "codex comment not preserved"
grep -q '^# profile section must survive$' "$CODEX_CFG" || fail "codex profile comment not preserved"

# Backups must contain the original contents.
CLAUDE_BAK="$(find "$USER_HOME" -maxdepth 1 -type f -name '.claude.json.bak-*' | head -n 1)"
CODEX_BAK="$(find "$USER_HOME/.codex" -maxdepth 1 -type f -name 'config.toml.bak-*' | head -n 1)"
ANTI_BAK="$(find "$USER_HOME/.gemini/config" -maxdepth 1 -type f -name 'mcp_config.json.bak-*' | head -n 1)"
[ -n "$CLAUDE_BAK" ] || fail "missing claude backup"
[ -n "$CODEX_BAK" ] || fail "missing codex backup"
[ -n "$ANTI_BAK" ] || fail "missing antigravity backup"
cmp -s "$CLAUDE_BAK" "$ORIG_DIR/claude.json" || fail "claude backup content mismatch"
cmp -s "$CODEX_BAK" "$ORIG_DIR/config.toml" || fail "codex backup content mismatch"
cmp -s "$ANTI_BAK" "$ORIG_DIR/mcp_config.json" || fail "antigravity backup content mismatch"

# Second run must be fully idempotent: unchanged, no new backups, same bytes.
BEFORE_SHA_CLAUDE="$(sha256_file "$CLAUDE_CFG")"
BEFORE_SHA_CODEX="$(sha256_file "$CODEX_CFG")"
BEFORE_SHA_ANTI="$(sha256_file "$ANTI_CFG")"
BACKUPS_BEFORE="$(find "$USER_HOME" -type f -name '*.bak-*' | wc -l | tr -d ' ')"
SETUP_OUT2="$(python3 "$SETUP" "${SETUP_ARGS[@]}" 2>&1)" || fail "second setup failed: $SETUP_OUT2"
assert_contains "$SETUP_OUT2" "[claude] $CLAUDE_CFG: unchanged" "setup idempotent claude"
assert_contains "$SETUP_OUT2" "[codex] $CODEX_CFG: unchanged" "setup idempotent codex"
assert_contains "$SETUP_OUT2" "[antigravity] $ANTI_CFG: unchanged" "setup idempotent antigravity"
BACKUPS_AFTER="$(find "$USER_HOME" -type f -name '*.bak-*' | wc -l | tr -d ' ')"
[ "$BACKUPS_BEFORE" = "$BACKUPS_AFTER" ] || fail "idempotent run created extra backups ($BACKUPS_BEFORE -> $BACKUPS_AFTER)"
assert_eq "$(sha256_file "$CLAUDE_CFG")" "$BEFORE_SHA_CLAUDE" "claude unchanged bytes"
assert_eq "$(sha256_file "$CODEX_CFG")" "$BEFORE_SHA_CODEX" "codex unchanged bytes"
assert_eq "$(sha256_file "$ANTI_CFG")" "$BEFORE_SHA_ANTI" "antigravity unchanged bytes"
pass "setup_mcp_clients.py updates all three clients atomically, backs up, preserves unrelated keys, idempotent"

# Dry-run --remove must not mutate anything.
REMOVE_DRY_OUT="$(python3 "$SETUP" --user-home "$USER_HOME" --dry-run --remove 2>&1)" \
	|| fail "setup --remove --dry-run failed: $REMOVE_DRY_OUT"
assert_contains "$REMOVE_DRY_OUT" "[dry-run] [claude] $CLAUDE_CFG: would_remove" "remove dry-run claude"
assert_contains "$REMOVE_DRY_OUT" "[dry-run] [codex] $CODEX_CFG: would_remove" "remove dry-run codex"
assert_contains "$REMOVE_DRY_OUT" "[dry-run] [antigravity] $ANTI_CFG: would_remove" "remove dry-run antigravity"
assert_eq "$(sha256_file "$CLAUDE_CFG")" "$BEFORE_SHA_CLAUDE" "remove dry-run claude unchanged"
assert_eq "$(sha256_file "$CODEX_CFG")" "$BEFORE_SHA_CODEX" "remove dry-run codex unchanged"
assert_eq "$(sha256_file "$ANTI_CFG")" "$BEFORE_SHA_ANTI" "remove dry-run antigravity unchanged"

# Actual --remove.
REMOVE_OUT="$(python3 "$SETUP" --user-home "$USER_HOME" --remove 2>&1)" \
	|| fail "setup --remove failed: $REMOVE_OUT"
assert_contains "$REMOVE_OUT" "[claude] $CLAUDE_CFG: removed (backup:" "remove claude"
assert_contains "$REMOVE_OUT" "[codex] $CODEX_CFG: removed (backup:" "remove codex"
assert_contains "$REMOVE_OUT" "[antigravity] $ANTI_CFG: removed (backup:" "remove antigravity"

python3 - "$CLAUDE_CFG" "$ORIG_DIR/claude.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
orig = json.load(open(sys.argv[2], encoding="utf-8"))
assert data["theme"] == "dark"
assert data["unrelated"] == {"keep": True}
assert "wx-todo-studio" not in data["mcpServers"]
assert data["mcpServers"]["other-server"] == orig["mcpServers"]["other-server"]
PY
python3 - "$CODEX_CFG" "$ORIG_DIR/config.toml" <<'PY'
import sys
try:
    import tomllib
except ImportError:
    tomllib = None
text = open(sys.argv[1], encoding="utf-8").read()
if tomllib:
    data = tomllib.loads(text)
    orig = tomllib.loads(open(sys.argv[2], encoding="utf-8").read())
    assert "wx-todo-studio" not in data["mcp_servers"]
    assert data["mcp_servers"]["other"] == orig["mcp_servers"]["other"]
    assert data["profiles"]["default"]["approval_policy"] == "on-request"
else:
    assert "[mcp_servers.wx-todo-studio]" not in text
    assert "[mcp_servers.wx-todo-studio.env]" not in text
    assert "[mcp_servers.other]" in text
PY
python3 - "$ANTI_CFG" "$ORIG_DIR/mcp_config.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
orig = json.load(open(sys.argv[2], encoding="utf-8"))
assert "wx-todo-studio" not in data["mcpServers"]
assert data["mcpServers"]["keep-me"] == orig["mcpServers"]["keep-me"]
assert data["ui"] == {"theme": "dark"}
PY

REMOVE_OUT2="$(python3 "$SETUP" --user-home "$USER_HOME" --remove 2>&1)" \
	|| fail "second --remove failed: $REMOVE_OUT2"
assert_contains "$REMOVE_OUT2" "[claude] $CLAUDE_CFG: unchanged" "remove idempotent claude"
assert_contains "$REMOVE_OUT2" "[codex] $CODEX_CFG: unchanged" "remove idempotent codex"
assert_contains "$REMOVE_OUT2" "[antigravity] $ANTI_CFG: unchanged" "remove idempotent antigravity"
pass "setup_mcp_clients.py --remove deletes only our entries and is idempotent"

# Fresh home: creates missing config files/directories, default command path,
# no env key when --env is omitted, and --clients filtering.
FRESH_HOME="$TMP_ROOT/fresh home"
FRESH_DRY="$(python3 "$SETUP" --user-home "$FRESH_HOME" --dry-run 2>&1)" \
	|| fail "fresh dry-run failed: $FRESH_DRY"
assert_contains "$FRESH_DRY" "[dry-run] [claude] $FRESH_HOME/.claude.json: would_add" "fresh dry-run claude"
assert_contains "$FRESH_DRY" "[dry-run] [codex] $FRESH_HOME/.codex/config.toml: would_add" "fresh dry-run codex"
assert_contains "$FRESH_DRY" "[dry-run] [antigravity] $FRESH_HOME/.gemini/config/mcp_config.json: would_add" "fresh dry-run antigravity"
assert_contains "$FRESH_DRY" "$REPO_ROOT/mcp-server/bin/wx-todo-mcp" "default command path"
assert_not_contains "$FRESH_DRY" '"env"' "fresh dry-run env absent"
[ ! -e "$FRESH_HOME/.claude.json" ] || fail "fresh dry-run created claude config"
[ ! -e "$FRESH_HOME/.codex" ] || fail "fresh dry-run created .codex dir"
[ ! -e "$FRESH_HOME/.gemini" ] || fail "fresh dry-run created .gemini dir"

FRESH_OUT="$(python3 "$SETUP" --user-home "$FRESH_HOME" 2>&1)" || fail "fresh setup failed: $FRESH_OUT"
assert_contains "$FRESH_OUT" "[claude] $FRESH_HOME/.claude.json: added" "fresh create claude"
assert_contains "$FRESH_OUT" "[codex] $FRESH_HOME/.codex/config.toml: added" "fresh create codex"
assert_contains "$FRESH_OUT" "[antigravity] $FRESH_HOME/.gemini/config/mcp_config.json: added" "fresh create antigravity"
python3 - "$FRESH_HOME" "$REPO_ROOT/mcp-server/bin/wx-todo-mcp" <<'PY'
import json, os, sys
try:
    import tomllib
except ImportError:
    tomllib = None
home, cmd = sys.argv[1:]
claude = json.load(open(os.path.join(home, ".claude.json"), encoding="utf-8"))
entry = claude["mcpServers"]["wx-todo-studio"]
assert entry == {"type": "stdio", "command": cmd, "args": []}
anti = json.load(open(os.path.join(home, ".gemini", "config", "mcp_config.json"), encoding="utf-8"))
assert anti["mcpServers"]["wx-todo-studio"] == {"command": cmd, "args": []}
codex_text = open(os.path.join(home, ".codex", "config.toml"), encoding="utf-8").read()
if tomllib:
    codex = tomllib.loads(codex_text)
    assert codex["mcp_servers"]["wx-todo-studio"] == {"command": cmd, "args": []}
else:
    assert "[mcp_servers.wx-todo-studio]" in codex_text
    assert f"command = {json.dumps(cmd)}" in codex_text
PY
pass "setup_mcp_clients.py creates missing configs with default command and no stray env"

# Symlinked config files are updated at their target, preserving the symlink.
LINK_HOME="$TMP_ROOT/link home"
DOTFILES_DIR="$TMP_ROOT/dotfiles dir"
mkdir -p "$LINK_HOME" "$DOTFILES_DIR"
printf '{"keep": true}\n' > "$DOTFILES_DIR/claude real.json"
ln -s "$DOTFILES_DIR/claude real.json" "$LINK_HOME/.claude.json"
LINK_OUT="$(python3 "$SETUP" --user-home "$LINK_HOME" --clients claude --command "/bin/echo" 2>&1)" \
	|| fail "symlink config setup failed: $LINK_OUT"
assert_contains "$LINK_OUT" "updated (backup:" "symlink config update"
[ -L "$LINK_HOME/.claude.json" ] || fail "setup replaced symlink with regular file"
python3 - "$DOTFILES_DIR/claude real.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
assert data["keep"] is True
assert data["mcpServers"]["wx-todo-studio"]["command"] == "/bin/echo"
PY
pass "setup_mcp_clients.py follows symlinked configs without replacing the symlink"

CLIENT_FILTER_HOME="$TMP_ROOT/filter home"
python3 "$SETUP" --user-home "$CLIENT_FILTER_HOME" --clients claude >/dev/null 2>&1 \
	|| fail "client filter run failed"
[ -f "$CLIENT_FILTER_HOME/.claude.json" ] || fail "client filter did not create claude config"
[ ! -e "$CLIENT_FILTER_HOME/.codex" ] || fail "client filter touched codex"
[ ! -e "$CLIENT_FILTER_HOME/.gemini" ] || fail "client filter touched antigravity"

# Malformed JSON is never clobbered.
BAD_HOME="$TMP_ROOT/bad json home"
mkdir -p "$BAD_HOME"
printf '{not valid json\n' > "$BAD_HOME/.claude.json"
cp "$BAD_HOME/.claude.json" "$TMP_ROOT/bad-claude.orig"
set +e
BAD_OUT="$(python3 "$SETUP" --user-home "$BAD_HOME" --clients claude 2>&1)"
BAD_RC=$?
set -e
[ "$BAD_RC" -ne 0 ] || fail "malformed JSON should exit non-zero"
assert_contains "$BAD_OUT" "invalid JSON" "malformed json error"
cmp -s "$BAD_HOME/.claude.json" "$TMP_ROOT/bad-claude.orig" || fail "malformed JSON file was modified"
if find "$BAD_HOME" -type f -name '*.bak-*' | grep -q .; then
	fail "malformed JSON should not create backup"
fi

# Conflicting inline Codex definition is detected safely.
CONFLICT_HOME="$TMP_ROOT/conflict home"
mkdir -p "$CONFLICT_HOME/.codex"
printf '[mcp_servers]\nwx-todo-studio = { command = "/bin/x" }\n' > "$CONFLICT_HOME/.codex/config.toml"
cp "$CONFLICT_HOME/.codex/config.toml" "$TMP_ROOT/conflict.orig"
set +e
CONFLICT_OUT="$(python3 "$SETUP" --user-home "$CONFLICT_HOME" --clients codex 2>&1)"
CONFLICT_RC=$?
set -e
[ "$CONFLICT_RC" -ne 0 ] || fail "conflicting codex definition should exit non-zero"
assert_contains "$CONFLICT_OUT" "conflicting" "conflict error"
cmp -s "$CONFLICT_HOME/.codex/config.toml" "$TMP_ROOT/conflict.orig" || fail "conflicting codex config modified"

# --remove on an empty home is a no-op and creates nothing.
EMPTY_HOME="$TMP_ROOT/empty home"
mkdir -p "$EMPTY_HOME"
EMPTY_OUT="$(python3 "$SETUP" --user-home "$EMPTY_HOME" --remove 2>&1)" \
	|| fail "remove on empty home failed: $EMPTY_OUT"
assert_contains "$EMPTY_OUT" "unchanged" "remove empty unchanged"
[ ! -e "$EMPTY_HOME/.claude.json" ] || fail "remove created claude config"
[ ! -e "$EMPTY_HOME/.codex" ] || fail "remove created .codex dir"
[ ! -e "$EMPTY_HOME/.gemini" ] || fail "remove created .gemini dir"

# Argument validation.
for bad_args in \
	"--server-name ../evil --dry-run" \
	"--clients bogus --dry-run" \
	"--env NOEQUALS --dry-run" \
	"--env BAD-KEY=1 --dry-run"; do
	set +e
	# shellcheck disable=SC2086
	BAD_ARGS_OUT="$(python3 "$SETUP" --user-home "$EMPTY_HOME" $bad_args 2>&1)"
	BAD_ARGS_RC=$?
	set -e
	[ "$BAD_ARGS_RC" -eq 2 ] || fail "expected exit 2 for [$bad_args], got $BAD_ARGS_RC: $BAD_ARGS_OUT"
done
for empty_flag in "--user-home=" "--command="; do
	set +e
	EMPTY_FLAG_OUT="$(python3 "$SETUP" "$empty_flag" --dry-run 2>&1)"
	EMPTY_FLAG_RC=$?
	set -e
	[ "$EMPTY_FLAG_RC" -eq 2 ] || fail "expected exit 2 for [$empty_flag], got $EMPTY_FLAG_RC: $EMPTY_FLAG_OUT"
done
pass "setup_mcp_clients.py rejects malformed/conflicting configs and bad arguments safely"

# ---------------------------------------------------------------------------
# 9. setup_mcp_clients.py --dry-run secret hygiene
# ---------------------------------------------------------------------------
SECRET_HOME="$TMP_ROOT/secret home"
mkdir -p "$SECRET_HOME/.codex"
SECRET_TOKEN="sk-secret-token-other-server-123456"
cat > "$SECRET_HOME/.claude.json" <<JSON_EOF
{"mcpServers":{"other-server":{"command":"/bin/echo","args":["hi"],"env":{"API_TOKEN":"$SECRET_TOKEN"}},"wx-todo-studio":{"type":"stdio","command":"/old/wx-todo-mcp","args":["--custom-flag","--api-token=sk-arg-secret-777777"]}},"theme":"dark"}
JSON_EOF
SECRET_DRY="$(python3 "$SETUP" --user-home "$SECRET_HOME" --clients claude --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "WX_TODO_HOME=$TMP_ROOT/new home" --dry-run 2>&1)" \
	|| fail "secret dry-run failed: $SECRET_DRY"
assert_not_contains "$SECRET_DRY" "$SECRET_TOKEN" "dry-run JSON secret leak"
assert_not_contains "$SECRET_DRY" "other-server" "dry-run JSON non-managed entry leak"
assert_not_contains "$SECRET_DRY" "sk-arg-secret-777777" "dry-run JSON arg secret leak"
assert_contains "$SECRET_DRY" "[dry-run] [claude] $SECRET_HOME/.claude.json: would_update" "secret dry-run summary header"
assert_contains "$SECRET_DRY" "managed entry: mcpServers.wx-todo-studio" "secret dry-run managed entry"
assert_contains "$SECRET_DRY" "$TMP_ROOT/New Tools/wx-todo-mcp" "secret dry-run managed command"
assert_contains "$SECRET_DRY" '"--custom-flag"' "dry-run JSON shows preserved custom args"
assert_contains "$SECRET_DRY" '"--api-token=[REDACTED]"' "dry-run JSON redacts secret-looking arg value"
assert_contains "$(cat "$SECRET_HOME/.claude.json")" "$SECRET_TOKEN" "secret dry-run mutated config"

# A secret passed via --env must also be redacted in the managed-entry summary.
SECRET_ENV_DRY="$(python3 "$SETUP" --user-home "$SECRET_HOME" --clients claude --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "API_TOKEN=sk-managed-secret-999999" --dry-run 2>&1)" \
	|| fail "secret env dry-run failed: $SECRET_ENV_DRY"
assert_not_contains "$SECRET_ENV_DRY" "sk-managed-secret-999999" "dry-run managed env secret leak"
assert_contains "$SECRET_ENV_DRY" '"API_TOKEN": "[REDACTED]"' "dry-run managed env redaction marker"
assert_not_contains "$SECRET_ENV_DRY" "$SECRET_TOKEN" "dry-run env JSON secret leak"

# TOML dry-run must never dump unrelated server lines or tokens either.
TOML_SECRET_HOME="$TMP_ROOT/toml secret home"
mkdir -p "$TOML_SECRET_HOME/.codex"
TOML_SECRET="sk-secret-token-toml-other-987654"
cat > "$TOML_SECRET_HOME/.codex/config.toml" <<TOML_EOF
[mcp_servers.other]
command = "/bin/echo"
env = { API_TOKEN = "$TOML_SECRET" }

[mcp_servers.wx-todo-studio]
command = "/old/wx-todo-mcp"
args = ["--custom-flag", "--api-token=sk-toml-arg-secret-888888"]
TOML_EOF
TOML_SECRET_DRY="$(python3 "$SETUP" --user-home "$TOML_SECRET_HOME" --clients codex --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "WX_TODO_HOME=$TMP_ROOT/new home" --dry-run 2>&1)" \
	|| fail "toml secret dry-run failed: $TOML_SECRET_DRY"
assert_not_contains "$TOML_SECRET_DRY" "$TOML_SECRET" "dry-run TOML secret leak"
assert_not_contains "$TOML_SECRET_DRY" "mcp_servers.other" "dry-run TOML non-managed entry leak"
assert_not_contains "$TOML_SECRET_DRY" "sk-toml-arg-secret-888888" "dry-run TOML arg secret leak"
assert_contains "$TOML_SECRET_DRY" "[dry-run] [codex] $TOML_SECRET_HOME/.codex/config.toml: would_update" "toml secret dry-run header"
assert_contains "$TOML_SECRET_DRY" "managed entry: mcp_servers.wx-todo-studio" "toml secret dry-run managed entry"
assert_contains "$TOML_SECRET_DRY" '"--custom-flag"' "dry-run TOML shows preserved custom args"
assert_contains "$TOML_SECRET_DRY" '"--api-token=[REDACTED]"' "dry-run TOML redacts secret-looking arg value"
assert_not_contains "$(cat "$TOML_SECRET_HOME/.codex/config.toml")" "New Tools" "toml dry-run mutated config"
pass "setup_mcp_clients.py --dry-run never leaks non-managed config lines or secret-looking values"

# ---------------------------------------------------------------------------
# 10. setup_mcp_clients.py preserves user customizations on reinstall
# ---------------------------------------------------------------------------
MERGE_HOME="$TMP_ROOT/merge home"
mkdir -p "$MERGE_HOME/.codex"
cat > "$MERGE_HOME/.claude.json" <<'JSON_EOF'
{
  "mcpServers": {
    "wx-todo-studio": {
      "type": "stdio",
      "command": "/old/wx-todo-mcp",
      "args": ["--custom-flag"],
      "env": {
        "WX_TODO_HOME": "/old/home",
        "USER_EXTRA": "keep-me"
      },
      "enabled": false,
      "startup_timeout_sec": 12
    }
  }
}
JSON_EOF
MERGE_JSON_OUT="$(python3 "$SETUP" --user-home "$MERGE_HOME" --clients claude --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "WX_TODO_HOME=$TMP_ROOT/new home" --env "EXTRA_FLAG=added" 2>&1)" \
	|| fail "json merge reinstall failed: $MERGE_JSON_OUT"
assert_contains "$MERGE_JSON_OUT" "updated (backup:" "json merge updated"
python3 - "$MERGE_HOME/.claude.json" "$TMP_ROOT/New Tools/wx-todo-mcp" "$TMP_ROOT/new home" <<'PY'
import json, sys
path, cmd, home = sys.argv[1:]
entry = json.load(open(path, encoding="utf-8"))["mcpServers"]["wx-todo-studio"]
assert entry["type"] == "stdio"
assert entry["command"] == cmd
assert entry["args"] == ["--custom-flag"], entry
assert entry["enabled"] is False, entry
assert entry["startup_timeout_sec"] == 12, entry
assert entry["env"] == {
    "WX_TODO_HOME": home,
    "USER_EXTRA": "keep-me",
    "EXTRA_FLAG": "added",
}, entry
PY
MERGE_JSON_SHA="$(sha256_file "$MERGE_HOME/.claude.json")"
MERGE_JSON_OUT2="$(python3 "$SETUP" --user-home "$MERGE_HOME" --clients claude --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "WX_TODO_HOME=$TMP_ROOT/new home" --env "EXTRA_FLAG=added" 2>&1)" \
	|| fail "json merge second run failed: $MERGE_JSON_OUT2"
assert_contains "$MERGE_JSON_OUT2" "[claude] $MERGE_HOME/.claude.json: unchanged" "json merge idempotent"
assert_eq "$(sha256_file "$MERGE_HOME/.claude.json")" "$MERGE_JSON_SHA" "json merge unchanged bytes"

cat > "$MERGE_HOME/.codex/config.toml" <<'TOML_EOF'
# user comment must survive
[mcp_servers.wx-todo-studio]
command = "/old/wx-todo-mcp"
args = ["--custom-flag"]
enabled = false

[mcp_servers.wx-todo-studio.env]
WX_TODO_HOME = "/old/home"
USER_EXTRA = "keep-me"

[mcp_servers.wx-todo-studio.custom]
flag = true
TOML_EOF
MERGE_TOML_OUT="$(python3 "$SETUP" --user-home "$MERGE_HOME" --clients codex --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "WX_TODO_HOME=$TMP_ROOT/new home" --env "EXTRA_FLAG=added" 2>&1)" \
	|| fail "toml merge reinstall failed: $MERGE_TOML_OUT"
assert_contains "$MERGE_TOML_OUT" "updated (backup:" "toml merge updated"
python3 - "$MERGE_HOME/.codex/config.toml" "$TMP_ROOT/New Tools/wx-todo-mcp" "$TMP_ROOT/new home" <<'PY'
import json, sys
try:
    import tomllib
except ImportError:
    tomllib = None
path, cmd, home = sys.argv[1:]
text = open(path, encoding="utf-8").read()
assert "# user comment must survive" in text
if tomllib:
    data = tomllib.loads(text)
    entry = data["mcp_servers"]["wx-todo-studio"]
    assert entry["command"] == cmd, entry
    assert entry["args"] == ["--custom-flag"], entry
    assert entry["enabled"] is False, entry
    assert entry["env"] == {
        "WX_TODO_HOME": home,
        "USER_EXTRA": "keep-me",
        "EXTRA_FLAG": "added",
    }, entry
    assert entry["custom"] == {"flag": True}, entry
else:
    assert "command = " + json.dumps(cmd) in text
    assert "enabled = false" in text
    assert 'USER_EXTRA = "keep-me"' in text
    assert 'EXTRA_FLAG = "added"' in text
PY
MERGE_TOML_SHA="$(sha256_file "$MERGE_HOME/.codex/config.toml")"
MERGE_TOML_OUT2="$(python3 "$SETUP" --user-home "$MERGE_HOME" --clients codex --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "WX_TODO_HOME=$TMP_ROOT/new home" --env "EXTRA_FLAG=added" 2>&1)" \
	|| fail "toml merge second run failed: $MERGE_TOML_OUT2"
assert_contains "$MERGE_TOML_OUT2" "[codex] $MERGE_HOME/.codex/config.toml: unchanged" "toml merge idempotent"
assert_eq "$(sha256_file "$MERGE_HOME/.codex/config.toml")" "$MERGE_TOML_SHA" "toml merge unchanged bytes"

# Inline TOML env tables are also merged without losing custom keys.
INLINE_HOME="$TMP_ROOT/inline toml home"
mkdir -p "$INLINE_HOME/.codex"
cat > "$INLINE_HOME/.codex/config.toml" <<'TOML_EOF'
[mcp_servers.wx-todo-studio]
command = "/old/wx-todo-mcp"
args = []
enabled = false
env = { WX_TODO_HOME = "/old/home", USER_EXTRA = "keep-me" }
TOML_EOF
INLINE_OUT="$(python3 "$SETUP" --user-home "$INLINE_HOME" --clients codex --command "$TMP_ROOT/New Tools/wx-todo-mcp" --env "WX_TODO_HOME=$TMP_ROOT/new home" --env "EXTRA_FLAG=added" 2>&1)" \
	|| fail "inline env merge failed: $INLINE_OUT"
assert_contains "$INLINE_OUT" "updated (backup:" "inline env merge updated"
python3 - "$INLINE_HOME/.codex/config.toml" "$TMP_ROOT/New Tools/wx-todo-mcp" "$TMP_ROOT/new home" <<'PY'
import sys
try:
    import tomllib
except ImportError:
    tomllib = None
path, cmd, home = sys.argv[1:]
text = open(path, encoding="utf-8").read()
if tomllib:
    entry = tomllib.loads(text)["mcp_servers"]["wx-todo-studio"]
    assert entry["command"] == cmd, entry
    assert entry["args"] == [], entry
    assert entry["enabled"] is False, entry
    assert entry["env"] == {
        "WX_TODO_HOME": home,
        "USER_EXTRA": "keep-me",
        "EXTRA_FLAG": "added",
    }, entry
else:
    assert 'USER_EXTRA = "keep-me"' in text
    assert 'EXTRA_FLAG = "added"' in text
PY
pass "setup_mcp_clients.py preserves user-enabled flags, custom args/env and custom tables on reinstall"

# ---------------------------------------------------------------------------
# 11. install_agent.sh rollback/wait hardening & uninstall_agent.sh error handling
# ---------------------------------------------------------------------------
ROLL_HOME="$TMP_ROOT/rollback home"
ROLL_PLIST_DIR="$TMP_ROOT/rollback agents"
ROLL_BIN_A="$TMP_ROOT/rollback-bin-a/core-daemon"
ROLL_BIN_B="$TMP_ROOT/rollback-bin-b/core-daemon"
mkdir -p "$(dirname "$ROLL_BIN_A")" "$(dirname "$ROLL_BIN_B")"
printf '#!/bin/sh\nexit 0\n' > "$ROLL_BIN_A"
printf '#!/bin/sh\nexit 0\n' > "$ROLL_BIN_B"
chmod +x "$ROLL_BIN_A" "$ROLL_BIN_B"
ROLL_PLIST_PATH="$ROLL_PLIST_DIR/com.wxtodostudio.core.plist"
rm -f "$FAKE_LAUNCHCTL_STATE"

ROLL_INSTALL_A="$(PATH="$FAKEBIN:$PATH" "$INSTALL" --binary "$ROLL_BIN_A" --home "$ROLL_HOME" --plist-dir "$ROLL_PLIST_DIR" 2>&1)" \
	|| fail "rollback setup install failed: $ROLL_INSTALL_A"
assert_contains "$ROLL_INSTALL_A" "Installed LaunchAgent" "rollback setup install"
assert_eq "$(plutil -extract ProgramArguments.0 raw -o - "$ROLL_PLIST_PATH")" "$ROLL_BIN_A" "rollback setup binary"
cp "$ROLL_PLIST_PATH" "$TMP_ROOT/rollback.expected-plist"

# Inject a one-shot bootstrap failure: the script must restore the old plist
# and re-bootstrap it instead of leaving the service broken.
FAIL_MARKER="$TMP_ROOT/fail-bootstrap-once"
: > "$FAIL_MARKER"
set +e
ROLL_FAIL_OUT="$(PATH="$FAKEBIN:$PATH" FAKE_LAUNCHCTL_FAIL_BOOTSTRAP_ONCE="$FAIL_MARKER" \
	"$INSTALL" --binary "$ROLL_BIN_B" --home "$ROLL_HOME" --plist-dir "$ROLL_PLIST_DIR" 2>&1)"
ROLL_FAIL_RC=$?
set -e
[ "$ROLL_FAIL_RC" -ne 0 ] || fail "install should exit non-zero when bootstrap fails ($ROLL_FAIL_OUT)"
assert_contains "$ROLL_FAIL_OUT" "Bootstrap failed: 5: Input/output error" "rollback surfaced bootstrap error"
assert_contains "$ROLL_FAIL_OUT" "restored previous plist" "rollback restored message"
assert_contains "$ROLL_FAIL_OUT" "re-bootstrapped previous LaunchAgent" "rollback re-bootstrap message"
cmp -s "$ROLL_PLIST_PATH" "$TMP_ROOT/rollback.expected-plist" || fail "rollback did not restore previous plist content"
[ -f "$FAKE_LAUNCHCTL_STATE" ] || fail "rollback did not re-bootstrap previous agent"
[ ! -e "$FAIL_MARKER" ] || fail "rollback failure marker was not consumed"
assert_eq "$(plutil -extract ProgramArguments.0 raw -o - "$ROLL_PLIST_PATH")" "$ROLL_BIN_A" "rollback plist binary"
if find "$ROLL_PLIST_DIR" -name '.com.wxtodostudio.core.*' | grep -q .; then
	fail "rollback left temporary plist/backup files behind"
fi

# When launchctl keeps reporting the old job loaded for a moment after bootout,
# install waits/polls before bootstrap instead of hitting a transient EIO.
LINGER_FILE="$TMP_ROOT/linger-count"
rm -f "$LINGER_FILE"
ROLL_LINGER_OUT="$(PATH="$FAKEBIN:$PATH" FAKE_LAUNCHCTL_LINGER_COUNT=2 FAKE_LAUNCHCTL_LINGER_FILE="$LINGER_FILE" \
	"$INSTALL" --binary "$ROLL_BIN_A" --home "$ROLL_HOME" --plist-dir "$ROLL_PLIST_DIR" 2>&1)" \
	|| fail "install with delayed unload failed: $ROLL_LINGER_OUT"
assert_contains "$ROLL_LINGER_OUT" "Installed LaunchAgent" "linger install installed"
assert_eq "$(cat "$LINGER_FILE")" "0" "linger poll waited for unload"
assert_eq "$(plutil -extract ProgramArguments.0 raw -o - "$ROLL_PLIST_PATH")" "$ROLL_BIN_A" "linger install binary"
rm -f "$LINGER_FILE"

# uninstall must distinguish "not loaded" from unexpected launchctl errors.
: > "$FAKE_LAUNCHCTL_STATE"
set +e
UNINSTALL_ERR_OUT="$(PATH="$FAKEBIN:$PATH" FAKE_LAUNCHCTL_PRINT_ERROR="Permission denied talking to launchd" \
	FAKE_LAUNCHCTL_PRINT_ERROR_RC=1 "$UNINSTALL" --plist-dir "$ROLL_PLIST_DIR" 2>&1)"
UNINSTALL_ERR_RC=$?
set -e
[ "$UNINSTALL_ERR_RC" -ne 0 ] || fail "uninstall should fail on unexpected launchctl print error: $UNINSTALL_ERR_OUT"
assert_contains "$UNINSTALL_ERR_OUT" "failed to query LaunchAgent" "uninstall unexpected error message"
assert_contains "$UNINSTALL_ERR_OUT" "Permission denied talking to launchd" "uninstall unexpected error detail"
assert_not_contains "$UNINSTALL_ERR_OUT" "is not loaded" "uninstall must not misreport unexpected error as not loaded"
[ -f "$ROLL_PLIST_PATH" ] || fail "uninstall removed plist after unexpected launchctl print error"
[ -f "$FAKE_LAUNCHCTL_STATE" ] || fail "uninstall unloaded agent after unexpected launchctl print error"
rm -f "$ROLL_PLIST_PATH" "$FAKE_LAUNCHCTL_STATE"
pass "install_agent.sh rolls back failed bootstrap and polls unload; uninstall_agent.sh distinguishes launchctl errors"

printf '\nAll ops tests passed (%d checks).\n' "$PASS"
