#!/usr/bin/env bash
# Hermetic end-to-end verification for wx-todo-studio:
#   1. starts core-daemon against a temp WX_TODO_HOME (never touches real data)
#   2. asserts the UDS socket mode is 0600 and /v1/health responds
#   3. drives wx-todo-mcp over stdio JSON-RPC (handshake, tools/list, task CRUD)
#   4. verifies SSE events (hello, task.changed) over the socket
#   5. stops core-daemon gracefully and asserts zero leftover sockets/snapshots
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

CORE_BIN="${WX_TODO_CORE_BIN:-$REPO_ROOT/core/bin/core-daemon}"
MCP_BIN="${WX_TODO_MCP_BIN:-$REPO_ROOT/mcp-server/bin/wx-todo-mcp}"

for bin in "$CORE_BIN" "$MCP_BIN"; do
	if [ ! -x "$bin" ]; then
		echo "e2e: missing executable: $bin" >&2
		echo "e2e: build first with 'make build-core build-mcp' (or override WX_TODO_CORE_BIN / WX_TODO_MCP_BIN)" >&2
		exit 1
	fi
done

# Hermetic: ignore any ambient WX_TODO_* pointers to live user data.
unset WX_TODO_HOME WX_TODO_SOCKET || true

TMP_BASE="${TMPDIR:-/tmp}"
TMP_BASE="${TMP_BASE%/}"
TMP_ROOT="$(mktemp -d "$TMP_BASE/wx-todo-e2e.XXXXXX")"
WX_HOME="$TMP_ROOT/home"
mkdir -p "$WX_HOME"
SOCKET_PATH="$WX_HOME/core.sock"
DAEMON_LOG="$TMP_ROOT/core-daemon.log"
SSE_LOG="$TMP_ROOT/sse.log"
SSE_ERR="$TMP_ROOT/sse.err"
DAEMON_PID=""
SSE_PID=""

cleanup() {
	rc=$?
	set +e
	if [ -n "$SSE_PID" ] && kill -0 "$SSE_PID" 2>/dev/null; then
		kill "$SSE_PID" 2>/dev/null
		wait "$SSE_PID" 2>/dev/null
	fi
	if [ -n "$DAEMON_PID" ] && kill -0 "$DAEMON_PID" 2>/dev/null; then
		kill -TERM "$DAEMON_PID" 2>/dev/null
		i=0
		while kill -0 "$DAEMON_PID" 2>/dev/null && [ "$i" -lt 50 ]; do
			sleep 0.1
			i=$((i + 1))
		done
		if kill -0 "$DAEMON_PID" 2>/dev/null; then
			kill -KILL "$DAEMON_PID" 2>/dev/null
		fi
		wait "$DAEMON_PID" 2>/dev/null
	fi
	if [ "$rc" -ne 0 ]; then
		echo "--- e2e diagnostics (failed) ---" >&2
		echo "core-daemon log (tail):" >&2
		tail -n 40 "$DAEMON_LOG" 2>/dev/null >&2
		echo "sse log (tail):" >&2
		tail -n 20 "$SSE_LOG" 2>/dev/null >&2
		echo "sse stderr (tail):" >&2
		tail -n 20 "$SSE_ERR" 2>/dev/null >&2
		if [ -f "$WX_HOME/mcp.stderr.log" ]; then
			echo "mcp stderr (tail):" >&2
			tail -n 30 "$WX_HOME/mcp.stderr.log" 2>/dev/null >&2
		fi
	fi
	rm -rf "$TMP_ROOT"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "e2e: starting core-daemon (WX_TODO_HOME=$WX_HOME)"
WX_TODO_HOME="$WX_HOME" "$CORE_BIN" >"$DAEMON_LOG" 2>&1 &
DAEMON_PID=$!

# 1. Wait for the socket (up to 20s).
ready=0
i=0
while [ "$i" -lt 200 ]; do
	if [ -S "$SOCKET_PATH" ]; then
		ready=1
		break
	fi
	if ! kill -0 "$DAEMON_PID" 2>/dev/null; then
		echo "e2e: core-daemon exited before creating $SOCKET_PATH" >&2
		DAEMON_PID=""
		exit 1
	fi
	sleep 0.1
	i=$((i + 1))
done
if [ "$ready" -ne 1 ]; then
	echo "e2e: timed out waiting for $SOCKET_PATH" >&2
	exit 1
fi
echo "e2e: OK socket created at $SOCKET_PATH"

# 2. Socket permissions must be exactly 0600.
if [ "$(uname -s)" = "Darwin" ]; then
	SOCK_MODE="$(stat -f '%Lp' "$SOCKET_PATH")"
else
	SOCK_MODE="$(stat -c '%a' "$SOCKET_PATH")"
fi
if [ "$SOCK_MODE" != "600" ]; then
	echo "e2e: FAIL socket mode is $SOCK_MODE, expected 600" >&2
	exit 1
fi
echo "e2e: OK socket mode is 0600"

# 3. Direct UDS health check via curl.
curl --silent --show-error --fail --max-time 5 \
	--unix-socket "$SOCKET_PATH" "http://localhost/v1/health" > "$TMP_ROOT/health.json"
CORE_VERSION="$(python3 - "$TMP_ROOT/health.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
assert isinstance(data, dict) and data, "health response must be a non-empty JSON object"
version = data.get("version")
print(version if isinstance(version, str) else "")
PY
)" || { echo "e2e: FAIL /v1/health returned malformed JSON" >&2; exit 1; }
echo "e2e: OK GET /v1/health over UDS (version ${CORE_VERSION:-unknown})"

# 3a. Read-only sync coverage endpoint (added in v1.8.0). Gate the strict
# assertion on the /v1/health version so pre-1.8.0 daemons stay supported.
if python3 - "$CORE_VERSION" <<'PY'
import re, sys
parts = [int(n) for n in re.findall(r"\d+", sys.argv[1])[:3]]
while len(parts) < 3:
	parts.append(0)
sys.exit(0 if tuple(parts) >= (1, 8, 0) else 1)
PY
then
	if ! COVERAGE_STATUS="$(curl --silent --show-error --output "$TMP_ROOT/coverage.json" --write-out '%{http_code}' --max-time 5 \
		--unix-socket "$SOCKET_PATH" "http://localhost/v1/sync/coverage")"; then
		echo "e2e: FAIL GET /v1/sync/coverage request failed over UDS" >&2
		exit 1
	fi
	if [ "$COVERAGE_STATUS" != "200" ]; then
		echo "e2e: FAIL GET /v1/sync/coverage returned HTTP $COVERAGE_STATUS, want 200" >&2
		cat "$TMP_ROOT/coverage.json" >&2 || true
		exit 1
	fi
	python3 - "$TMP_ROOT/coverage.json" <<'PY'
import json, re, sys
raw = open(sys.argv[1], encoding="utf-8").read()
data = json.loads(raw)
assert isinstance(data, dict), f"coverage response must be a JSON object: {data}"
assert data.get("ok") is True, f"coverage ok != true: {data}"
for key in ("deferred_sessions", "skipped_voice_total"):
	value = data.get(key)
	assert isinstance(value, int) and not isinstance(value, bool), (
		f"coverage {key} must be an integer: {data}"
	)
	assert value >= 0, f"coverage {key} must be >= 0: {data}"
assert not re.search(r"(?i)\b[0-9a-f]{64}\b", raw), "raw key leaked in /v1/sync/coverage"
assert not re.search(r"\bsk-[A-Za-z0-9_-]{8,}", raw), "API key leaked in /v1/sync/coverage"
PY
	echo "e2e: OK GET /v1/sync/coverage (ok=true, integer deferred_sessions/skipped_voice_total)"
else
	echo "e2e: SKIP GET /v1/sync/coverage (core-daemon version ${CORE_VERSION:-unknown} < 1.8.0; endpoint added in v1.8.0)"
fi

# 3b. Invalid WeChat image ID must be rejected with HTTP 400 over UDS.
IMG_STATUS="$(curl --silent --show-error --output "$TMP_ROOT/image-invalid.json" --write-out '%{http_code}' --max-time 5 \
	--unix-socket "$SOCKET_PATH" "http://localhost/v1/wechat/images/not-a-valid-id")"
if [ "$IMG_STATUS" != "400" ]; then
	echo "e2e: FAIL GET /v1/wechat/images/not-a-valid-id returned HTTP $IMG_STATUS, want 400" >&2
	cat "$TMP_ROOT/image-invalid.json" >&2 || true
	exit 1
fi
echo "e2e: OK GET /v1/wechat/images/not-a-valid-id rejected with 400"

# 3c. Opt-in Apple Reminders sync must be a disabled no-op before any osascript spawn.
REM_STATUS="$(curl --silent --show-error --output "$TMP_ROOT/reminders-disabled.json" --write-out '%{http_code}' --max-time 5 \
	--unix-socket "$SOCKET_PATH" -X POST -H 'Content-Type: application/json' --data '{}' "http://localhost/v1/reminders/sync")"
if [ "$REM_STATUS" != "200" ]; then
	echo "e2e: FAIL POST /v1/reminders/sync (disabled) returned HTTP $REM_STATUS, want 200" >&2
	cat "$TMP_ROOT/reminders-disabled.json" >&2 || true
	exit 1
fi
python3 - "$TMP_ROOT/reminders-disabled.json" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
assert data.get("ok") is True, f"unexpected reminders response: {data}"
assert data.get("enabled") is False, f"reminders sync should be disabled by default: {data}"
for key in ("created", "updated", "completed", "skipped"):
    assert data.get(key) == 0, f"disabled reminders sync {key} != 0: {data}"
assert data.get("list_name"), f"disabled reminders sync missing list_name: {data}"
PY
echo "e2e: OK POST /v1/reminders/sync disabled no-op (enabled=false)"

# 4. Start the SSE listener before triggering mutations.
curl --silent --show-error --no-buffer --max-time 60 \
	--unix-socket "$SOCKET_PATH" "http://localhost/v1/events" \
	>"$SSE_LOG" 2>"$SSE_ERR" &
SSE_PID=$!

sse_have() {
	grep -q "$1" "$SSE_LOG" 2>/dev/null
}
sse_wait() {
	local pattern="$1" timeout_tenths="$2" label="$3"
	local n=0
	while [ "$n" -lt "$timeout_tenths" ]; do
		if sse_have "$pattern"; then
			return 0
		fi
		if ! kill -0 "$SSE_PID" 2>/dev/null; then
			echo "e2e: SSE curl exited before receiving $label" >&2
			cat "$SSE_ERR" >&2 || true
			return 1
		fi
		sleep 0.1
		n=$((n + 1))
	done
	return 1
}
if ! sse_wait 'hello' 100 'hello event'; then
	echo "e2e: FAIL did not receive SSE hello event" >&2
	exit 1
fi
echo "e2e: OK SSE hello event received"

# 5. Drive wx-todo-mcp over stdio JSON-RPC.
python3 - "$MCP_BIN" "$WX_HOME" "$TMP_ROOT/health.json" <<'PY'
import json
import os
import re
import select
import subprocess
import sys
import time

mcp_bin, wx_home, direct_health_path = sys.argv[1:4]

env = dict(os.environ)
env["WX_TODO_HOME"] = wx_home
env.pop("WX_TODO_SOCKET", None)

stderr_path = os.path.join(wx_home, "mcp.stderr.log")
stderr_file = open(stderr_path, "wb")
proc = subprocess.Popen(
    [mcp_bin],
    stdin=subprocess.PIPE,
    stdout=subprocess.PIPE,
    stderr=stderr_file,
    bufsize=0,
    env=env,
)

buffer = b""
next_id = 0
HEX_SECRET_RE = re.compile(r"\b[0-9a-fA-F]{64}\b")
API_SECRET_RE = re.compile(r"sk-[A-Za-z0-9_-]{8,}")


def read_line(timeout=20.0):
    global buffer
    deadline = time.monotonic() + timeout
    while b"\n" not in buffer:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise AssertionError("timed out waiting for MCP response")
        ready, _, _ = select.select([proc.stdout.fileno()], [], [], remaining)
        if not ready:
            raise AssertionError("timed out waiting for MCP response")
        chunk = os.read(proc.stdout.fileno(), 65536)
        if not chunk:
            if buffer.strip():
                line, buffer = buffer, b""
                return line.decode("utf-8")
            raise AssertionError("MCP server closed stdout unexpectedly")
        buffer += chunk
    line, buffer = buffer.split(b"\n", 1)
    return line.decode("utf-8")


def send(message, expect_response=True):
    data = (json.dumps(message, ensure_ascii=False) + "\n").encode("utf-8")
    proc.stdin.write(data)
    proc.stdin.flush()
    if not expect_response:
        return None
    raw = read_line()
    resp = json.loads(raw)
    assert resp.get("jsonrpc") == "2.0", f"bad jsonrpc version: {resp}"
    assert "error" not in resp, f"unexpected JSON-RPC error: {resp}"
    return resp


def rpc(method, params=None):
    global next_id
    next_id += 1
    message = {"jsonrpc": "2.0", "id": next_id, "method": method}
    if params is not None:
        message["params"] = params
    resp = send(message)
    assert resp.get("id") == next_id, f"id mismatch: {resp}"
    return resp["result"]


def raw_tool_call(name, arguments=None):
    params = {"name": name}
    if arguments is not None:
        params["arguments"] = arguments
    result = rpc("tools/call", params)
    content = result.get("content")
    assert isinstance(content, list) and content, f"missing content: {result}"
    assert content[0].get("type") == "text", f"non-text content: {content[0]}"
    return result, content[0].get("text", "")


def call_tool(name, arguments=None):
    result, text = raw_tool_call(name, arguments)
    if result.get("isError"):
        raise AssertionError(f"tool {name} failed: {text}")
    return result, text


def text_json(text):
    return json.loads(text)


def find_task_id(obj):
    if isinstance(obj, dict):
        task = obj.get("task")
        if isinstance(task, dict) and isinstance(task.get("id"), str):
            return task["id"]
        if isinstance(obj.get("id"), str) and ("title" in obj or "status" in obj):
            return obj["id"]
        for value in obj.values():
            found = find_task_id(value)
            if found:
                return found
    elif isinstance(obj, list):
        for item in obj:
            found = find_task_id(item)
            if found:
                return found
    return None


def find_tasks(obj):
    if isinstance(obj, dict):
        if isinstance(obj.get("tasks"), list):
            return obj["tasks"]
        for value in obj.values():
            found = find_tasks(value)
            if found is not None:
                return found
    elif isinstance(obj, list) and all(isinstance(item, dict) for item in obj):
        return obj
    return None


try:
    init = rpc(
        "initialize",
        {
            "protocolVersion": "2025-06-18",
            "capabilities": {},
            "clientInfo": {"name": "wx-todo-e2e", "version": "1.0.0"},
        },
    )
    assert init.get("protocolVersion") == "2025-06-18", f"protocolVersion: {init}"
    server_info = init.get("serverInfo")
    assert isinstance(server_info, dict) and server_info.get("name") == "wx-todo-studio", init
    with open(direct_health_path, encoding="utf-8") as fh:
        core_version = json.load(fh).get("version")
    assert isinstance(core_version, str) and core_version, f"missing core version: {core_version}"
    assert server_info.get("version") == core_version, (
        f"MCP serverInfo.version {server_info.get('version')!r} != core version {core_version!r}"
    )
    print(f"e2e: OK MCP initialize handshake (serverInfo {core_version})")

    # notifications/initialized (no response expected)
    send({"jsonrpc": "2.0", "method": "notifications/initialized"}, expect_response=False)

    ping = rpc("ping")
    assert ping == {}, f"ping result: {ping}"

    tools = rpc("tools/list").get("tools")
    assert isinstance(tools, list), f"tools/list returned: {tools}"
    names = {tool.get("name") for tool in tools}
    expected = {
        "todo_list",
        "todo_add",
        "todo_complete",
        "todo_sync_now",
        "wechat_status",
        "core_health",
        "todo_context",
        "todo_digest",
        "chat_search",
        "chat_history",
        "contact_query",
    }
    missing = expected - names
    assert not missing, f"tools/list missing: {sorted(missing)}"
    assert len(tools) == len(expected), f"tools/list exposed {len(tools)} tools, want {len(expected)}"
    print(f"e2e: OK MCP tools/list exposes all {len(expected)} tools")

    # core_health: must succeed cleanly and pass through v1.8 coverage fields
    # exactly as reported by the daemon while staying free of raw secrets.
    _, health_text = call_tool("core_health")
    health = text_json(health_text)
    assert isinstance(health, dict) and health, f"unexpected health: {health_text}"
    assert health.get("ok") is True, f"core_health ok != true: {health_text}"
    assert health.get("status") == "ok", f"core_health status != ok: {health_text}"
    assert isinstance(health.get("version"), str) and health["version"], f"core_health missing version: {health_text}"
    assert not HEX_SECRET_RE.search(health_text), "raw key leaked in core_health"
    assert not API_SECRET_RE.search(health_text), "API key leaked in core_health"
    direct_health = json.load(open(direct_health_path, encoding="utf-8"))
    for key in ("last_run_sessions_deferred", "deferred_sessions", "skipped_voice_total"):
        if key in direct_health:
            assert key in health, f"core_health dropped {key}: {health_text}"
            assert health[key] == direct_health[key], (
                f"core_health changed {key}: got {health[key]!r}, want {direct_health[key]!r}"
            )
    print("e2e: OK MCP core_health")

    # wechat_status: hermetic home has no real WeChat data, so an error result
    # is acceptable, but it must never contain raw keys.
    status_result, status_text = raw_tool_call("wechat_status")
    assert not HEX_SECRET_RE.search(status_text), "raw key leaked in wechat_status"
    if status_result.get("isError"):
        print("e2e: OK MCP wechat_status handled unavailable WeChat data (no raw keys)")
    else:
        status = text_json(status_text)
        assert isinstance(status, dict), f"unexpected wechat_status: {status_text}"
        print("e2e: OK MCP wechat_status (no raw keys)")

    # chat_search / chat_history / contact_query: hermetic home has no
    # decrypted WeChat data, so they must degrade cleanly with available=false
    # (zero crashes, zero raw secret leaks).
    search_result, search_text = raw_tool_call("chat_search", {"q": "测试", "limit": 5})
    assert not search_result.get("isError"), f"chat_search should degrade cleanly: {search_text}"
    assert not HEX_SECRET_RE.search(search_text), "raw key leaked in chat_search"
    assert not API_SECRET_RE.search(search_text), "API key leaked in chat_search"
    search = text_json(search_text)
    assert isinstance(search, dict), f"unexpected chat_search result: {search_text}"
    assert search.get("ok") is True, f"chat_search ok != true: {search_text}"
    assert search.get("available") is False, f"chat_search should be unavailable without WeChat DB: {search_text}"
    assert search.get("results") == [], f"chat_search results should be empty: {search_text}"
    print("e2e: OK MCP chat_search returns clean available=false without WeChat DB")

    for tool_name, tool_args in (("chat_history", {"talker": "wxid_not_present"}), ("contact_query", {})):
        tool_result, tool_text = raw_tool_call(tool_name, tool_args)
        assert not tool_result.get("isError"), f"{tool_name} should degrade cleanly: {tool_text}"
        assert not HEX_SECRET_RE.search(tool_text), f"raw key leaked in {tool_name}"
        assert not API_SECRET_RE.search(tool_text), f"API key leaked in {tool_name}"
        payload = text_json(tool_text)
        assert isinstance(payload, dict) and payload.get("available") is False, (
            f"{tool_name} should be unavailable without WeChat DB: {tool_text}"
        )
    print("e2e: OK MCP chat_history/contact_query return clean available=false without WeChat DB")

    # todo_add
    title = "E2E smoke task for packaging pipeline"
    _, added_text = call_tool(
        "todo_add", {"title": title, "detail": "Created by scripts/e2e_verify.sh"}
    )
    added = text_json(added_text)
    task_id = find_task_id(added)
    assert task_id, f"could not find created task id in: {added_text}"
    print(f"e2e: OK MCP todo_add created task {task_id}")

    # todo_list with a query filter
    _, list_text = call_tool("todo_list", {"q": "E2E smoke"})
    tasks = find_tasks(text_json(list_text))
    assert tasks is not None, f"todo_list response has no tasks array: {list_text}"
    assert any(
        isinstance(task, dict) and str(task.get("id")) == str(task_id) for task in tasks
    ), f"created task {task_id} missing from todo_list result: {list_text}"
    assert title in list_text, f"task title missing from todo_list result: {list_text}"
    print("e2e: OK MCP todo_list returns created task")

    # todo_context: manual task should degrade cleanly with available=false
    _, ctx_text = call_tool("todo_context", {"id": task_id, "before": 2, "after": 2})
    ctx = text_json(ctx_text)
    assert isinstance(ctx, dict), f"unexpected todo_context result: {ctx_text}"
    assert ctx.get("available") is False, f"expected manual task context unavailable: {ctx_text}"
    assert ctx.get("reason") == "manual_task", f"unexpected todo_context reason: {ctx_text}"
    print("e2e: OK MCP todo_context returns manual_task for manual task")

    # todo_digest: returns categorized Markdown digest and counts without secrets.
    _, digest_text = call_tool("todo_digest")
    digest = text_json(digest_text)
    assert isinstance(digest, dict), f"unexpected todo_digest result: {digest_text}"
    markdown = digest.get("markdown")
    assert isinstance(markdown, str) and markdown, f"todo_digest missing markdown: {digest_text}"
    counts = digest.get("counts")
    assert isinstance(counts, dict), f"todo_digest missing counts: {digest_text}"
    for key in ("overdue", "today", "upcoming", "later", "done_today"):
        assert key in counts, f"todo_digest counts missing {key}: {digest_text}"
    assert title in markdown, f"created task title missing from digest markdown: {digest_text}"
    assert not HEX_SECRET_RE.search(digest_text), "raw key leaked in todo_digest"
    print("e2e: OK MCP todo_digest returns markdown and counts")

    # todo_complete
    _, done_text = call_tool("todo_complete", {"id": task_id, "status": "done"})
    done = text_json(done_text)
    assert isinstance(done, dict), f"unexpected todo_complete result: {done_text}"

    _, done_list_text = call_tool("todo_list", {"status": "done", "q": "E2E smoke"})
    done_tasks = find_tasks(text_json(done_list_text)) or []
    matched = [
        task
        for task in done_tasks
        if isinstance(task, dict) and str(task.get("id")) == str(task_id)
    ]
    assert matched, f"completed task {task_id} missing from done list: {done_list_text}"
    if "status" in matched[0]:
        assert matched[0]["status"] == "done", f"task status not done: {matched[0]}"
    print("e2e: OK MCP todo_complete marks task done")

    # todo_sync_now: accepted in incremental mode; a clear tool error is
    # tolerated in this hermetic home because there is no WeChat data.
    sync_result, sync_text = raw_tool_call("todo_sync_now", {"mode": "incremental"})
    if sync_result.get("isError"):
        print("e2e: OK MCP todo_sync_now returned a clear tool error without WeChat data")
    else:
        sync = text_json(sync_text)
        assert isinstance(sync, dict), f"unexpected sync response: {sync_text}"
        print("e2e: OK MCP todo_sync_now accepted")

    # Clean shutdown via EOF.
    proc.stdin.close()
    try:
        rc = proc.wait(timeout=5)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait()
        raise AssertionError("MCP server did not exit after stdin EOF")
    assert rc == 0, (
        f"MCP server exited with code {rc}; stderr:\n"
        f"{open(stderr_path, 'rb').read().decode('utf-8', 'replace')}"
    )
    stderr_data = open(stderr_path, "rb").read().decode("utf-8", "replace")
    assert not HEX_SECRET_RE.search(stderr_data), "secret-like hex found in MCP stderr"
    print("e2e: OK MCP server exited cleanly on EOF")
except BaseException:
    try:
        proc.kill()
        proc.wait(timeout=2)
    except Exception:
        pass
    raise
finally:
    try:
        stderr_file.close()
    except Exception:
        pass
PY

# 6. Verify SSE delivery of task.changed events.
if ! sse_wait 'task\.changed' 100 'task.changed event'; then
	echo "e2e: FAIL did not receive SSE task.changed event" >&2
	exit 1
fi
echo "e2e: OK SSE task.changed event received"

# 7. Gracefully stop daemon on SIGTERM and assert cleanup.
kill "$SSE_PID" 2>/dev/null || true
wait "$SSE_PID" 2>/dev/null || true
SSE_PID=""

echo "e2e: stopping core-daemon with SIGTERM"
kill -TERM "$DAEMON_PID"
stop_i=0
while kill -0 "$DAEMON_PID" 2>/dev/null && [ "$stop_i" -lt 100 ]; do
	sleep 0.1
	stop_i=$((stop_i + 1))
done
if kill -0 "$DAEMON_PID" 2>/dev/null; then
	echo "e2e: FAIL core-daemon did not exit within 10s of SIGTERM" >&2
	kill -KILL "$DAEMON_PID" 2>/dev/null || true
	DAEMON_PID=""
	exit 1
fi
set +e
wait "$DAEMON_PID"
DAEMON_RC=$?
set -e
DAEMON_PID=""
if [ "$DAEMON_RC" -ne 0 ]; then
	echo "e2e: FAIL core-daemon exited with code $DAEMON_RC (expected graceful exit 0)" >&2
	exit 1
fi

if [ -e "$SOCKET_PATH" ]; then
	echo "e2e: FAIL socket still exists after shutdown: $SOCKET_PATH" >&2
	exit 1
fi
LEFTOVER_SOCKS="$(find "$WX_HOME" -name '*.sock' -print 2>/dev/null | wc -l | tr -d ' ')"
if [ "$LEFTOVER_SOCKS" != "0" ]; then
	echo "e2e: FAIL leftover .sock files under $WX_HOME: $LEFTOVER_SOCKS" >&2
	exit 1
fi
if [ -d "$WX_HOME/snapshots" ]; then
	LEFTOVER_SNAP="$(find "$WX_HOME/snapshots" -type f -print 2>/dev/null | wc -l | tr -d ' ')"
	if [ "$LEFTOVER_SNAP" != "0" ]; then
		echo "e2e: FAIL leftover snapshot files under $WX_HOME/snapshots: $LEFTOVER_SNAP" >&2
		exit 1
	fi
fi
echo "e2e: OK daemon stopped gracefully; zero leftover sockets or snapshots"

echo "e2e: PASS — all checks succeeded"
