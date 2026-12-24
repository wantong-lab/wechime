#!/usr/bin/env python3
"""Safely register wx-todo-studio's MCP server with local AI clients.

Supported clients (all per-user, no sudo required):
  claude       ~/.claude.json                       (JSON, mcpServers)
  codex        ~/.codex/config.toml                 (TOML, [mcp_servers.<name>])
  antigravity  ~/.gemini/config/mcp_config.json     (JSON, mcpServers)

Properties:
  * Idempotent: repeated runs converge and do not rewrite unchanged files.
  * Backs up every existing config file before modifying it
    (<config>.bak-<UTC timestamp>), preserving its permissions.
  * Writes atomically (temp file in the same directory + os.replace).
  * Never touches unrelated keys/sections or comments in existing configs.
  * Updates an existing entry by merging only managed fields (command,
    --env keys, missing args default), preserving user customizations such as
    enabled = false, custom args/flags and extra env keys.
  * --dry-run prints a safe structured summary (target path, action, and the
    managed wx-todo-studio entry with secret-looking values redacted) without
    ever dumping raw config lines, creating files, backups, or dirs.
  * --remove deletes only our server entry and leaves other servers intact.
  * Malformed JSON/TOML or conflicting definitions cause a safe error for that
    client instead of clobbering the file.
"""

import argparse
import datetime as _dt
import json
import os
import re
import shutil
import stat
import sys
import tempfile
from pathlib import Path

DEFAULT_SERVER_NAME = "wx-todo-studio"
SERVER_NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")
ENV_KEY_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")
CLIENT_ORDER = ("claude", "codex", "antigravity")
SENSITIVE_KEY_RE = re.compile(
    r"(?i)(token|secret|password|passwd|pwd|api[_-]?key|apikey|auth|"
    r"credential|bearer|cookie|private|session|key)"
)
SENSITIVE_ARG_FLAG_RE = re.compile(
    r"(?i)^(--?[A-Za-z0-9_-]*(?:token|secret|password|passwd|pwd|api[-_]?key|apikey|auth|bearer|cookie|key))=(.*)$"
)
SENSITIVE_ARG_FLAG_ONLY_RE = re.compile(
    r"(?i)^--?[A-Za-z0-9_-]*(?:token|secret|password|passwd|pwd|api[-_]?key|apikey|auth|bearer|cookie|key)$"
)
SECRET_VALUE_PATTERNS = (
    (re.compile(r"(?i)\b(bearer)\s+[A-Za-z0-9._~+/-]+=*"), r"\1 [REDACTED]"),
    (re.compile(r"\bsk-[A-Za-z0-9_-]{4,}"), "sk-[REDACTED]"),
    (re.compile(r"\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+"), "[REDACTED]"),
    (re.compile(r"\b(?:ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_]{8,}"), "[REDACTED]"),
    (re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{8,}"), "[REDACTED]"),
    (re.compile(r"\bAKIA[0-9A-Z]{12,}"), "[REDACTED]"),
    (re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----.*"), "[REDACTED]"),
    (re.compile(r"\b[0-9a-fA-F]{32,}\b"), "[REDACTED]"),
)

try:  # Python 3.11+
    import tomllib as _tomllib
except ImportError:  # pragma: no cover - older system python
    _tomllib = None


class ConfigError(Exception):
    """A config file could not be safely parsed/edited."""


# ---------------------------------------------------------------------------
# Generic helpers
# ---------------------------------------------------------------------------


def repo_root() -> Path:
    return Path(__file__).resolve().parents[2]


def default_command() -> Path:
    return repo_root() / "mcp-server" / "bin" / "wx-todo-mcp"


def normalize_abs(path: Path) -> Path:
    expanded = os.path.expanduser(str(path))
    return Path(os.path.abspath(expanded))


def parse_env(items):
    env = {}
    for item in items or []:
        if "=" not in item:
            raise ValueError(f"--env expects KEY=VALUE, got: {item!r}")
        key, value = item.split("=", 1)
        if not ENV_KEY_RE.match(key):
            raise ValueError(f"invalid environment variable name: {key!r}")
        if key in env:
            raise ValueError(f"duplicate --env key: {key!r}")
        env[key] = value
    return env


def parse_clients(raw: str):
    selected = []
    for part in raw.split(","):
        name = part.strip().lower()
        if not name:
            continue
        if name not in CLIENT_ORDER:
            raise ValueError(
                f"unknown client {name!r}; choose from: {', '.join(CLIENT_ORDER)}"
            )
        if name not in selected:
            selected.append(name)
    if not selected:
        raise ValueError("--clients must select at least one client")
    return [c for c in CLIENT_ORDER if c in selected]


def ensure_parent_dir(path: Path):
    parent = path.parent
    if parent.exists():
        if not parent.is_dir():
            raise ConfigError(f"parent path is not a directory: {parent}")
        return
    parent.mkdir(parents=True, mode=0o700)
    try:
        os.chmod(parent, 0o700)
    except OSError:
        pass


def backup_path_for(path: Path) -> Path:
    stamp = _dt.datetime.now(_dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    candidate = path.with_name(f"{path.name}.bak-{stamp}")
    counter = 1
    while candidate.exists():
        candidate = path.with_name(f"{path.name}.bak-{stamp}-{counter}")
        counter += 1
    return candidate


def atomic_write_text(path: Path, text: str, mode: int):
    ensure_parent_dir(path)
    fd, tmp_name = tempfile.mkstemp(prefix=f".{path.name}.", dir=str(path.parent))
    tmp_path = Path(tmp_name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as handle:
            handle.write(text)
            handle.flush()
            os.fsync(handle.fileno())
        os.chmod(tmp_path, mode)
        os.replace(tmp_path, path)
    except BaseException:
        try:
            tmp_path.unlink()
        except OSError:
            pass
        raise


def redact_value_text(value: str) -> str:
    text = str(value)
    for pattern, replacement in SECRET_VALUE_PATTERNS:
        text = pattern.sub(replacement, text)
    return text


def redact_env(env: dict) -> dict:
    safe = {}
    for key, value in env.items():
        if SENSITIVE_KEY_RE.search(key):
            safe[key] = "[REDACTED]"
        else:
            safe[key] = redact_value_text(value)
    return safe


def redact_arg_value(value):
    if isinstance(value, str):
        return redact_value_text(value)
    if isinstance(value, list):
        return [redact_arg_value(item) for item in value]
    if isinstance(value, dict):
        return {
            key: (
                "[REDACTED]"
                if SENSITIVE_KEY_RE.search(str(key))
                else redact_arg_value(item)
            )
            for key, item in value.items()
        }
    return value


def redact_args(args):
    if not isinstance(args, list):
        return []
    safe = []
    redact_next = False
    for item in args:
        if redact_next:
            safe.append("[REDACTED]")
            redact_next = False
            continue
        if isinstance(item, str):
            match = SENSITIVE_ARG_FLAG_RE.match(item)
            if match:
                safe.append(f"{match.group(1)}=[REDACTED]")
                continue
            if SENSITIVE_ARG_FLAG_ONLY_RE.match(item):
                safe.append(item)
                redact_next = True
                continue
        safe.append(redact_arg_value(item))
    return safe


def format_safe_entry(
    label: str, server_name: str, command: str, env: dict, args=None
):
    """Return (managed_path, lines) for the managed wx-todo-studio entry only."""
    safe_command = redact_value_text(command)
    safe_env = redact_env(env)
    safe_args = redact_args(args if args is not None else [])
    if label == "codex":
        header = f"mcp_servers.{server_name}"
        lines = [
            f"[{header}]",
            f"command = {toml_quote(safe_command)}",
            f"args = {_toml_value(safe_args)}",
        ]
        if safe_env:
            lines.append("")
            lines.append(f"[{header}.env]")
            for key, value in safe_env.items():
                lines.append(f"{key} = {toml_quote(value)}")
        return header, lines
    header = f"mcpServers.{server_name}"
    entry = {"command": safe_command, "args": safe_args}
    if label == "claude":
        entry = {"type": "stdio", **entry}
    if safe_env:
        entry["env"] = safe_env
    return header, json.dumps(entry, indent=2, ensure_ascii=False).splitlines()


def print_managed_summary(
    label: str, server_name: str, action: str, command: str, env: dict, args=None
):
    header, lines = format_safe_entry(label, server_name, command, env, args)
    if action == "remove":
        print(f"  managed entry: {header} (remove)")
        return
    if action == "unchanged":
        print(f"  managed entry: {header} (unchanged)")
        return
    print(f"  managed entry: {header}")
    for line in lines:
        print(f"    {line}")


def report_change(label: str, path: Path, action: str, dry_run: bool, backup=None):
    if action == "unchanged":
        verb = "unchanged"
    elif dry_run:
        verb = "would_" + action
    else:
        verb = {"add": "added", "update": "updated", "remove": "removed"}.get(
            action, action
        )
    prefix = "[dry-run] " if dry_run else ""
    line = f"{prefix}[{label}] {path}: {verb}"
    if backup is not None:
        line += f" (backup: {backup})"
    print(line)


# ---------------------------------------------------------------------------
# JSON clients (Claude Code, Antigravity)
# ---------------------------------------------------------------------------


def resolve_config_path(path: Path) -> Path:
    """Follow a symlinked config file so atomic replace updates its target."""
    try:
        if path.is_symlink():
            return path.resolve(strict=False)
    except OSError:
        pass
    return path


def read_existing_text(path: Path):
    if not path.exists():
        return None
    if not path.is_file():
        raise ConfigError(f"not a regular file: {path}")
    try:
        return path.read_text(encoding="utf-8")
    except OSError as exc:
        raise ConfigError(f"cannot read {path}: {exc}") from exc


def build_json_entry(label: str, command: str, env: dict):
    if label == "claude":
        entry = {"type": "stdio", "command": command, "args": []}
    else:
        entry = {"command": command, "args": []}
    if env:
        entry["env"] = dict(env)
    return entry


def merge_json_entry(existing_entry, desired_entry, server_name):
    """Preserve user customizations while enforcing managed fields."""
    if not isinstance(existing_entry, dict):
        raise ConfigError(
            f"existing mcpServers.{server_name} entry is not an object; edit manually"
        )
    merged = dict(existing_entry)
    if "type" in desired_entry:
        merged["type"] = desired_entry["type"]
    merged["command"] = desired_entry["command"]
    if merged.get("args") is None:
        merged["args"] = list(desired_entry.get("args", []))
    desired_env = desired_entry.get("env") or {}
    if desired_env:
        existing_env = merged.get("env")
        if existing_env is None:
            existing_env = {}
        elif not isinstance(existing_env, dict):
            raise ConfigError(
                f"existing env for mcpServers.{server_name} is not an object; edit manually"
            )
        merged_env = dict(existing_env)
        merged_env.update(desired_env)
        merged["env"] = merged_env
    return merged


def transform_json_text(existing_text, server_name, entry, remove):
    """Returns (new_text, changed)."""
    if existing_text is None or existing_text.strip() == "":
        data = {}
    else:
        try:
            data = json.loads(existing_text)
        except json.JSONDecodeError as exc:
            raise ConfigError(f"invalid JSON: {exc}") from exc
        if not isinstance(data, dict):
            raise ConfigError("top-level JSON value must be an object")

    servers = data.get("mcpServers")
    if servers is None:
        servers = {}
    elif not isinstance(servers, dict):
        raise ConfigError('"mcpServers" must be a JSON object')

    if remove:
        if server_name not in servers:
            return existing_text, False, None
        del servers[server_name]
        data["mcpServers"] = servers
        expected_entry = None
    else:
        if server_name in servers:
            merged_entry = merge_json_entry(servers[server_name], entry, server_name)
        else:
            merged_entry = entry
        servers[server_name] = merged_entry
        data["mcpServers"] = servers
        expected_entry = merged_entry

    new_text = json.dumps(data, indent=2, ensure_ascii=False) + "\n"
    # Self-check before touching disk.
    reparsed = json.loads(new_text)
    if not isinstance(reparsed, dict):
        raise ConfigError("internal error: rendered JSON is not an object")
    if remove:
        if server_name in reparsed.get("mcpServers", {}):
            raise ConfigError("internal error: server entry still present after removal")
    else:
        if reparsed.get("mcpServers", {}).get(server_name) != expected_entry:
            raise ConfigError("internal error: server entry differs after render")
    changed = new_text != existing_text
    return new_text, changed, expected_entry


def process_json_client(label, path, server_name, entry, remove, dry_run):
    path = resolve_config_path(path)
    try:
        existing_text = read_existing_text(path)
        new_text, changed, effective_entry = transform_json_text(
            existing_text, server_name, entry, remove
        )
    except ConfigError as exc:
        print(f"[{label}] error: {path}: {exc}", file=sys.stderr)
        return False

    effective_source = effective_entry if isinstance(effective_entry, dict) else entry
    effective_args = effective_source.get("args", [])

    if not changed:
        report_change(label, path, "unchanged", dry_run)
        if dry_run:
            print_managed_summary(
                label,
                server_name,
                "unchanged",
                entry["command"],
                entry.get("env", {}),
                effective_args,
            )
        return True

    action = "remove" if remove else ("add" if existing_text is None else "update")
    if dry_run:
        report_change(label, path, action, dry_run=True)
        print_managed_summary(
            label,
            server_name,
            action,
            entry["command"],
            entry.get("env", {}),
            effective_args,
        )
        return True

    backup = None
    mode = 0o600
    if existing_text is not None:
        try:
            mode = stat.S_IMODE(path.stat().st_mode)
        except OSError:
            mode = 0o600
        backup = backup_path_for(path)
        try:
            shutil.copy2(path, backup)
        except OSError as exc:
            print(f"[{label}] error: failed to back up {path}: {exc}", file=sys.stderr)
            return False
    try:
        atomic_write_text(path, new_text, mode)
    except OSError as exc:
        print(f"[{label}] error: failed to write {path}: {exc}", file=sys.stderr)
        return False
    report_change(label, path, action, dry_run=False, backup=backup)
    return True


# ---------------------------------------------------------------------------
# TOML client (Codex)
# ---------------------------------------------------------------------------


def toml_quote(value: str) -> str:
    # JSON basic string escapes are a valid subset of TOML basic strings.
    return json.dumps(value, ensure_ascii=False)


def render_codex_block(server_name: str, command: str, env: dict) -> str:
    lines = [
        f"[mcp_servers.{server_name}]",
        f"command = {toml_quote(command)}",
        "args = []",
    ]
    if env:
        lines.append("")
        lines.append(f"[mcp_servers.{server_name}.env]")
        for key, value in env.items():
            lines.append(f"{key} = {toml_quote(value)}")
    return "\n".join(lines) + "\n"


def _split_dotted_key(text: str):
    parts = []
    buf = []
    quote = None
    i = 0
    length = len(text)
    while i < length:
        ch = text[i]
        if quote == '"':
            if ch == "\\" and i + 1 < length:
                buf.append(text[i + 1])
                i += 2
                continue
            if ch == '"':
                quote = None
                i += 1
                continue
            buf.append(ch)
            i += 1
        elif quote == "'":
            if ch == "'":
                quote = None
                i += 1
                continue
            buf.append(ch)
            i += 1
        else:
            if ch in ('"', "'"):
                quote = ch
                i += 1
            elif ch == ".":
                parts.append("".join(buf).strip())
                buf = []
                i += 1
            elif ch in " \t":
                i += 1
            elif ch == "]":
                break
            else:
                buf.append(ch)
                i += 1
    if quote is not None:
        return None
    parts.append("".join(buf).strip())
    if any(part == "" for part in parts):
        return None
    return tuple(parts)


def detect_table_header(line: str):
    """Returns (is_array, parts) for a TOML table header line, else None."""
    stripped = line.strip()
    if not stripped.startswith("["):
        return None
    is_array = stripped.startswith("[[")
    open_len = 2 if is_array else 1
    inner = stripped[open_len:]
    # Find the first closing bracket outside quotes.
    quote = None
    i = 0
    end = -1
    while i < len(inner):
        ch = inner[i]
        if quote == '"':
            if ch == "\\" and i + 1 < len(inner):
                i += 2
                continue
            if ch == '"':
                quote = None
        elif quote == "'":
            if ch == "'":
                quote = None
        else:
            if ch in ('"', "'"):
                quote = ch
            elif ch == "]":
                end = i
                break
        i += 1
    if end < 0:
        return None
    rest = inner[end:]
    if is_array:
        if not rest.startswith("]]"):
            return None
        trailing = rest[2:]
    else:
        trailing = rest[1:]
    trailing = trailing.strip()
    if trailing and not trailing.startswith("#"):
        return None
    parts = _split_dotted_key(inner[:end])
    if parts is None:
        return None
    return is_array, parts


def _update_multiline_state(line: str, state):
    i = 0
    length = len(line)
    while i < length:
        if state is None:
            ch = line[i]
            if ch == "#":
                break
            if line.startswith('"""', i):
                state = '"""'
                i += 3
                continue
            if line.startswith("'''", i):
                state = "'''"
                i += 3
                continue
            if ch == '"':
                i += 1
                while i < length:
                    if line[i] == "\\":
                        i += 2
                        continue
                    if line[i] == '"':
                        i += 1
                        break
                    i += 1
                continue
            if ch == "'":
                end = line.find("'", i + 1)
                i = length if end < 0 else end + 1
                continue
            i += 1
        elif state == '"""':
            end = line.find('"""', i)
            if end < 0:
                return state
            backslashes = 0
            k = end - 1
            while k >= 0 and line[k] == "\\":
                backslashes += 1
                k -= 1
            if backslashes % 2 == 1:
                i = end + 1
                continue
            state = None
            i = end + 3
        else:
            end = line.find("'''", i)
            if end < 0:
                return state
            state = None
            i = end + 3
    return state


def _scan_codex_blocks(text: str, server_name: str):
    lines = text.splitlines()
    blocks = []
    current = {"header": None, "start": 0}
    state = None
    for idx, line in enumerate(lines):
        if state is None:
            header = detect_table_header(line)
            if header is not None:
                current["end"] = idx
                blocks.append(current)
                current = {"header": header, "start": idx}
        state = _update_multiline_state(line, state)
    current["end"] = len(lines)
    blocks.append(current)

    def is_managed(header):
        if header is None:
            return False
        is_array, parts = header
        if is_array:
            return False
        return len(parts) >= 2 and parts[0] == "mcp_servers" and parts[1] == server_name

    def check_conflict(block):
        header = block["header"]
        if is_managed(header):
            return
        part_lines = lines[block["start"] : block["end"]]
        if header is not None and header[0]:
            if len(header[1]) >= 1 and header[1][0] == "mcp_servers":
                raise ConfigError(
                    "conflicting [[mcp_servers]] array-of-tables definition; edit manually"
                )
            return
        if header is None:
            for raw in part_lines:
                stripped = raw.strip()
                if not stripped or stripped.startswith("#"):
                    continue
                if re.match(r"""^mcp_servers\s*[.=]""", stripped):
                    raise ConfigError(
                        "conflicting root-level mcp_servers assignment; edit manually"
                    )
            return
        parts = header[1]
        if len(parts) == 1 and parts[0] == "mcp_servers":
            escaped = re.escape(server_name)
            pattern = re.compile(
                rf"""^\s*(?:{escaped}|"{escaped}"|'{escaped}')\s*(?:\.|=)"""
            )
            for raw in part_lines:
                if pattern.match(raw):
                    raise ConfigError(
                        f"conflicting dotted/inline definition for mcp_servers.{server_name}; edit manually"
                    )

    for block in blocks:
        if block["header"] is not None or (block["start"] == 0 and block["end"] > 0):
            check_conflict(block)
    return lines, blocks, is_managed


def _find_key_line_in_block(block_lines, key):
    pattern = re.compile(
        rf"""^\s*(?:{re.escape(key)}|"{re.escape(key)}"|'{re.escape(key)}')\s*="""
    )
    state = None
    for idx in range(1, len(block_lines)):
        line = block_lines[idx]
        if state is None:
            stripped = line.strip()
            if stripped and not stripped.startswith("#") and pattern.match(line):
                return idx
        state = _update_multiline_state(line, state)
    return -1


def _insert_index_for_block(block_lines):
    idx = len(block_lines)
    while idx > 1 and block_lines[idx - 1].strip() == "":
        idx -= 1
    return idx


def _leading_ws(line: str) -> str:
    return line[: len(line) - len(line.lstrip(" \t"))]


def _upsert_toml_key(block_lines, key, rendered_value):
    lines = list(block_lines)
    idx = _find_key_line_in_block(lines, key)
    if idx >= 0:
        indent = _leading_ws(lines[idx])
        lines[idx] = f"{indent}{key} = {rendered_value}"
        return lines
    insert_at = _insert_index_for_block(lines)
    lines.insert(insert_at, f"{key} = {rendered_value}")
    return lines


def _ensure_toml_key(block_lines, key, rendered_value):
    lines = list(block_lines)
    if _find_key_line_in_block(lines, key) >= 0:
        return lines
    insert_at = _insert_index_for_block(lines)
    lines.insert(insert_at, f"{key} = {rendered_value}")
    return lines


def _toml_key(key) -> str:
    key = str(key)
    if re.match(r"^[A-Za-z0-9_-]+$", key):
        return key
    return toml_quote(key)


def _toml_value(value) -> str:
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (int, float)):
        return str(value)
    if isinstance(value, (list, tuple)):
        return "[" + ", ".join(_toml_value(item) for item in value) + "]"
    if isinstance(value, dict):
        if not value:
            return "{}"
        items = ", ".join(
            f"{_toml_key(key)} = {_toml_value(item)}" for key, item in value.items()
        )
        return "{ " + items + " }"
    return toml_quote(str(value))


def _render_inline_env(env, indent: str = "") -> str:
    if not env:
        return f"{indent}env = {{}}"
    items = ", ".join(
        f"{_toml_key(key)} = {_toml_value(value)}" for key, value in env.items()
    )
    return f"{indent}env = {{ {items} }}"


def _find_assignment(text: str) -> int:
    quote = None
    i = 0
    while i < len(text):
        ch = text[i]
        if quote is not None:
            if quote == '"' and ch == "\\" and i + 1 < len(text):
                i += 2
                continue
            if ch == quote:
                quote = None
            i += 1
            continue
        if ch in ('"', "'"):
            quote = ch
            i += 1
            continue
        if ch == "=":
            return i
        i += 1
    return -1


def _split_outside_quotes(text: str):
    parts = []
    buf = []
    quote = None
    depth = 0
    i = 0
    while i < len(text):
        ch = text[i]
        if quote is not None:
            buf.append(ch)
            if quote == '"' and ch == "\\" and i + 1 < len(text):
                buf.append(text[i + 1])
                i += 2
                continue
            if ch == quote:
                quote = None
            i += 1
            continue
        if ch in ('"', "'"):
            quote = ch
            buf.append(ch)
            i += 1
            continue
        if ch in "[{":
            depth += 1
        elif ch in "]}":
            depth -= 1
        if ch == "," and depth == 0:
            parts.append("".join(buf))
            buf = []
            i += 1
            continue
        buf.append(ch)
        i += 1
    if quote is not None:
        raise ConfigError("unterminated string in inline env table; edit manually")
    if "".join(buf).strip():
        parts.append("".join(buf))
    return parts


def _unquote_toml_key(raw: str) -> str:
    raw = raw.strip()
    if len(raw) >= 2 and raw[0] == '"' and raw[-1] == '"':
        try:
            return json.loads(raw)
        except json.JSONDecodeError as exc:
            raise ConfigError(f"invalid quoted key in inline env table: {exc}") from exc
    if len(raw) >= 2 and raw[0] == "'" and raw[-1] == "'":
        return raw[1:-1]
    if not raw:
        raise ConfigError("empty key in inline env table; edit manually")
    return raw


def _parse_toml_scalar(raw: str):
    raw = raw.strip()
    if len(raw) >= 2 and raw[0] == '"' and raw[-1] == '"':
        try:
            return json.loads(raw)
        except json.JSONDecodeError as exc:
            raise ConfigError(f"invalid string in inline env table: {exc}") from exc
    if len(raw) >= 2 and raw[0] == "'" and raw[-1] == "'":
        return raw[1:-1]
    if raw == "true":
        return True
    if raw == "false":
        return False
    if re.match(r"^[+-]?\d+$", raw):
        return int(raw)
    if re.match(r"^[+-]?(?:\d+\.\d*|\d*\.\d+)(?:[eE][+-]?\d+)?$", raw):
        return float(raw)
    if raw.startswith("[") and raw.endswith("]"):
        inner = raw[1:-1].strip()
        if not inner:
            return []
        return [_parse_toml_scalar(item) for item in _split_outside_quotes(inner)]
    raise ConfigError("unsupported value in inline env table; edit manually")


def _parse_inline_env_line(line: str) -> dict:
    stripped = line.strip()
    eq = _find_assignment(stripped)
    if eq < 0 or _unquote_toml_key(stripped[:eq]) != "env":
        raise ConfigError("inline env assignment is malformed; edit manually")
    value_part = stripped[eq + 1 :].strip()
    if not value_part.startswith("{"):
        raise ConfigError("inline env value is not a table; edit manually")
    depth = 0
    quote = None
    end = -1
    i = 0
    while i < len(value_part):
        ch = value_part[i]
        if quote is not None:
            if quote == '"' and ch == "\\" and i + 1 < len(value_part):
                i += 2
                continue
            if ch == quote:
                quote = None
            i += 1
            continue
        if ch in ('"', "'"):
            quote = ch
            i += 1
            continue
        if ch == "{":
            depth += 1
        elif ch == "}":
            depth -= 1
            if depth == 0:
                end = i
                break
        i += 1
    if end < 0:
        raise ConfigError("unterminated inline env table; edit manually")
    trailing = value_part[end + 1 :].strip()
    if trailing and not trailing.startswith("#"):
        raise ConfigError("unexpected characters after inline env table; edit manually")
    body = value_part[1:end].strip()
    env = {}
    if not body:
        return env
    for item in _split_outside_quotes(body):
        item = item.strip()
        if not item:
            continue
        item_eq = _find_assignment(item)
        if item_eq < 0:
            raise ConfigError("malformed entry in inline env table; edit manually")
        key = _unquote_toml_key(item[:item_eq])
        env[key] = _parse_toml_scalar(item[item_eq + 1 :])
    return env


def _parse_existing_codex_env(existing_text, server_name, inline_line=None):
    if _tomllib is None:
        if inline_line is None:
            raise ConfigError(
                "cannot safely merge an inline env table without tomllib; edit manually"
            )
        return _parse_inline_env_line(inline_line)
    try:
        parsed = _tomllib.loads(existing_text)
    except Exception as exc:
        raise ConfigError(f"invalid TOML: {exc}") from exc
    servers = parsed.get("mcp_servers")
    if servers is None:
        return {}
    if not isinstance(servers, dict):
        raise ConfigError('"mcp_servers" must be a TOML table')
    entry = servers.get(server_name)
    if entry is None:
        return {}
    if not isinstance(entry, dict):
        raise ConfigError(f"existing mcp_servers.{server_name} is not a table")
    env_value = entry.get("env")
    if env_value is None:
        return {}
    if not isinstance(env_value, dict):
        raise ConfigError(f"existing env for mcp_servers.{server_name} is not a table")
    return dict(env_value)


def _effective_codex_args(existing_text, server_name, lines, main_block):
    main_lines = lines[main_block["start"] : main_block["end"]]
    if _tomllib is not None:
        try:
            parsed = _tomllib.loads(existing_text)
        except Exception as exc:
            raise ConfigError(f"invalid TOML: {exc}") from exc
        servers = parsed.get("mcp_servers")
        if not isinstance(servers, dict):
            return []
        entry = servers.get(server_name)
        if not isinstance(entry, dict):
            return []
        args = entry.get("args")
        if args is None:
            return []
        if isinstance(args, list):
            return args
        raise ConfigError(
            f"mcp_servers.{server_name}.args is not an array; edit manually"
        )
    idx = _find_key_line_in_block(main_lines, "args")
    if idx < 0:
        return []
    eq = _find_assignment(main_lines[idx])
    if eq < 0:
        raise ConfigError(
            f"malformed args line for mcp_servers.{server_name}; edit manually"
        )
    value = _parse_toml_scalar(main_lines[idx][eq + 1 :].strip())
    if not isinstance(value, list):
        raise ConfigError(
            f"mcp_servers.{server_name}.args is not an array; edit manually"
        )
    return value


def transform_codex_text(existing_text, server_name, command, env, remove):
    if existing_text is None or existing_text.strip() == "":
        existing_text = ""
    lines, blocks, is_managed = _scan_codex_blocks(existing_text, server_name)

    managed_blocks = [b for b in blocks if is_managed(b["header"])]
    main_header = (False, ("mcp_servers", server_name))
    env_header = (False, ("mcp_servers", server_name, "env"))
    main_blocks = [b for b in managed_blocks if b["header"] == main_header]
    env_blocks = [b for b in managed_blocks if b["header"] == env_header]

    if remove:
        if not managed_blocks:
            return existing_text, False, []
        kept_lines = []
        for block in blocks:
            if is_managed(block["header"]):
                continue
            kept_lines.extend(lines[block["start"] : block["end"]])
        while kept_lines and kept_lines[-1].strip() == "":
            kept_lines.pop()
        new_text = "\n".join(kept_lines) + ("\n" if kept_lines else "")
        _validate_codex_rendered(new_text, server_name, command, env, remove)
        return new_text, new_text != existing_text, []

    if not managed_blocks:
        block_text = render_codex_block(server_name, command, env)
        result_lines = list(lines)
        while result_lines and result_lines[-1].strip() == "":
            result_lines.pop()
        if result_lines:
            result_lines.append("")
        result_lines.extend(block_text.rstrip("\n").splitlines())
        new_text = "\n".join(result_lines) + ("\n" if result_lines else "")
        _validate_codex_rendered(new_text, server_name, command, env, remove)
        return new_text, new_text != existing_text, []

    if len(main_blocks) > 1:
        raise ConfigError(f"duplicate [mcp_servers.{server_name}] tables; edit manually")
    if len(env_blocks) > 1:
        raise ConfigError(
            f"duplicate [mcp_servers.{server_name}.env] tables; edit manually"
        )
    if not main_blocks:
        raise ConfigError(
            f"found mcp_servers.{server_name} sub-tables without a main table; edit manually"
        )
    if env_blocks:
        main_block = main_blocks[0]
        main_lines = lines[main_block["start"] : main_block["end"]]
        if _find_key_line_in_block(main_lines, "env") >= 0:
            raise ConfigError(
                f"duplicate env definitions for mcp_servers.{server_name}; edit manually"
            )

    effective_args = _effective_codex_args(
        existing_text, server_name, lines, main_blocks[0]
    )
    out_lines = []
    main_written = False
    for block in blocks:
        header = block["header"]
        if not is_managed(header):
            out_lines.extend(lines[block["start"] : block["end"]])
            continue
        if header == main_header and not main_written:
            main_written = True
            block_lines = list(lines[block["start"] : block["end"]])
            block_lines = _upsert_toml_key(block_lines, "command", toml_quote(command))
            block_lines = _ensure_toml_key(block_lines, "args", "[]")
            inline_idx = _find_key_line_in_block(block_lines, "env")
            if inline_idx >= 0:
                if env:
                    inline_original = block_lines[inline_idx]
                    if "}" not in inline_original:
                        raise ConfigError(
                            f"multi-line inline env table for mcp_servers.{server_name}; edit manually"
                        )
                    existing_env = _parse_existing_codex_env(
                        existing_text, server_name, inline_original
                    )
                    existing_env.update(env)
                    block_lines[inline_idx] = _render_inline_env(
                        existing_env, _leading_ws(inline_original)
                    )
            elif env and not env_blocks:
                insert_at = _insert_index_for_block(block_lines)
                insert_lines = []
                if insert_at > 0 and block_lines[insert_at - 1].strip() != "":
                    insert_lines.append("")
                insert_lines.append(f"[mcp_servers.{server_name}.env]")
                for key, value in env.items():
                    insert_lines.append(f"{key} = {toml_quote(value)}")
                block_lines[insert_at:insert_at] = insert_lines
            out_lines.extend(block_lines)
        elif header == env_header:
            block_lines = list(lines[block["start"] : block["end"]])
            for key, value in env.items():
                block_lines = _upsert_toml_key(block_lines, key, toml_quote(value))
            out_lines.extend(block_lines)
        else:
            # Preserve custom sub-tables such as [mcp_servers.<name>.tools].
            out_lines.extend(lines[block["start"] : block["end"]])

    new_text = "\n".join(out_lines) + ("\n" if out_lines else "")
    _validate_codex_rendered(new_text, server_name, command, env, remove)
    return new_text, new_text != existing_text, effective_args


def _validate_codex_rendered(new_text, server_name, command, env, remove):
    if _tomllib is not None:
        try:
            parsed = _tomllib.loads(new_text)
        except Exception as exc:  # tomllib.TOMLDecodeError
            raise ConfigError(f"internal error: rendered TOML is invalid: {exc}") from exc
        servers = parsed.get("mcp_servers", {})
        if remove:
            if server_name in servers:
                raise ConfigError("internal error: codex entry still present after removal")
            return
        entry = servers.get(server_name)
        if not isinstance(entry, dict) or entry.get("command") != command:
            raise ConfigError("internal error: codex entry command mismatch after render")
        if not isinstance(entry.get("args"), list):
            raise ConfigError("internal error: codex entry args missing after render")
        if env:
            actual_env = entry.get("env")
            if not isinstance(actual_env, dict):
                raise ConfigError("internal error: codex entry env missing after render")
            for key, value in env.items():
                if actual_env.get(key) != value:
                    raise ConfigError("internal error: codex entry env mismatch after render")
        return

    # Minimal structural guard for Python versions without tomllib.
    if new_text.count("[[") != 0 and "[[mcp_servers]]" in new_text:
        raise ConfigError("internal error: unexpected array table in rendered TOML")
    if not remove:
        if f"[mcp_servers.{server_name}]" not in new_text:
            raise ConfigError("internal error: rendered TOML missing server header")
        if f"command = {toml_quote(command)}" not in new_text:
            raise ConfigError("internal error: rendered TOML missing command")


def process_codex_client(path, server_name, command, env, remove, dry_run):
    path = resolve_config_path(path)
    try:
        existing_text = read_existing_text(path)
        new_text, changed, effective_args = transform_codex_text(
            existing_text, server_name, command, env, remove
        )
    except ConfigError as exc:
        print(f"[codex] error: {path}: {exc}", file=sys.stderr)
        return False

    if not changed:
        report_change("codex", path, "unchanged", dry_run)
        if dry_run:
            print_managed_summary(
                "codex", server_name, "unchanged", command, env, effective_args
            )
        return True

    action = "remove" if remove else ("add" if existing_text is None else "update")
    if dry_run:
        report_change("codex", path, action, dry_run=True)
        print_managed_summary(
            "codex", server_name, action, command, env, effective_args
        )
        return True

    backup = None
    mode = 0o600
    if existing_text is not None:
        try:
            mode = stat.S_IMODE(path.stat().st_mode)
        except OSError:
            mode = 0o600
        backup = backup_path_for(path)
        try:
            shutil.copy2(path, backup)
        except OSError as exc:
            print(f"[codex] error: failed to back up {path}: {exc}", file=sys.stderr)
            return False
    try:
        atomic_write_text(path, new_text, mode)
    except OSError as exc:
        print(f"[codex] error: failed to write {path}: {exc}", file=sys.stderr)
        return False
    report_change("codex", path, action, dry_run=False, backup=backup)
    return True


# ---------------------------------------------------------------------------
# CLI
# ---------------------------------------------------------------------------


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description=(
            "Idempotently register (or remove) wx-todo-studio's standalone MCP "
            "server with Claude Code, Codex, and Antigravity."
        ),
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog=(
            "Examples:\n"
            "  ops/mcp/setup_mcp_clients.py --dry-run\n"
            "  ops/mcp/setup_mcp_clients.py\n"
            "  ops/mcp/setup_mcp_clients.py --clients claude,codex --remove\n"
        ),
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="show planned changes without writing files, backups, or directories",
    )
    parser.add_argument(
        "--remove",
        action="store_true",
        help="remove the wx-todo-studio MCP entry from selected clients",
    )
    parser.add_argument(
        "--clients",
        default=",".join(CLIENT_ORDER),
        metavar="LIST",
        help="comma-separated clients: claude,codex,antigravity (default: all)",
    )
    parser.add_argument(
        "--user-home",
        default=None,
        metavar="DIR",
        help="override the user home directory (for tests; default: $HOME)",
    )
    parser.add_argument(
        "--command",
        default=None,
        metavar="PATH",
        help="path to the wx-todo-mcp executable (default: <repo>/mcp-server/bin/wx-todo-mcp)",
    )
    parser.add_argument(
        "--server-name",
        default=DEFAULT_SERVER_NAME,
        metavar="NAME",
        help=f"MCP server key (default: {DEFAULT_SERVER_NAME})",
    )
    parser.add_argument(
        "--env",
        action="append",
        default=[],
        metavar="KEY=VALUE",
        help="extra environment variable for the MCP server entry (repeatable)",
    )
    return parser


def client_paths(home: Path):
    return {
        "claude": home / ".claude.json",
        "codex": home / ".codex" / "config.toml",
        "antigravity": home / ".gemini" / "config" / "mcp_config.json",
    }


def main(argv=None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if not SERVER_NAME_RE.match(args.server_name):
        print(
            "error: --server-name must match [A-Za-z0-9][A-Za-z0-9_-]{0,63}",
            file=sys.stderr,
        )
        return 2
    try:
        selected_clients = parse_clients(args.clients)
        env = parse_env(args.env)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2

    if args.user_home is not None:
        if args.user_home == "":
            print("error: --user-home must not be empty", file=sys.stderr)
            return 2
        home = normalize_abs(Path(args.user_home))
    else:
        home = Path.home()
    if args.command is not None:
        if args.command == "":
            print("error: --command must not be empty", file=sys.stderr)
            return 2
        command = normalize_abs(Path(args.command))
    else:
        command = normalize_abs(default_command())
    paths = client_paths(home)

    ok = True
    for client in selected_clients:
        path = paths[client]
        if client == "codex":
            ok = process_codex_client(
                path, args.server_name, str(command), env, args.remove, args.dry_run
            ) and ok
        else:
            entry = build_json_entry(client, str(command), env)
            ok = process_json_client(
                client, path, args.server_name, entry, args.remove, args.dry_run
            ) and ok
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
