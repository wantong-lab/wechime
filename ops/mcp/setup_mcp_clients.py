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
  * --dry-run prints planned changes without creating files, backups, or dirs.
  * --remove deletes only our server entry and leaves other servers intact.
  * Malformed JSON/TOML or conflicting definitions cause a safe error for that
    client instead of clobbering the file.
"""

import argparse
import datetime as _dt
import difflib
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
MAX_DIFF_LINES = 80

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


def print_diff(path: Path, old_text: str, new_text: str):
    diff = list(
        difflib.unified_diff(
            (old_text or "").splitlines(),
            new_text.splitlines(),
            fromfile=str(path),
            tofile=str(path),
            lineterm="",
        )
    )
    if not diff:
        return
    total = len(diff)
    if total > MAX_DIFF_LINES:
        diff = diff[:MAX_DIFF_LINES]
        diff.append(f"... ({total - MAX_DIFF_LINES} more diff lines truncated)")
    for line in diff:
        print(line)


def report_change(label: str, path: Path, action: str, dry_run: bool, backup=None):
    if action == "unchanged":
        verb = "unchanged"
    elif dry_run:
        verb = "would_" + action
    else:
        verb = {"create": "created", "update": "updated", "remove": "removed"}.get(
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
            return existing_text, False
        del servers[server_name]
        data["mcpServers"] = servers
    else:
        servers[server_name] = entry
        data["mcpServers"] = servers

    new_text = json.dumps(data, indent=2, ensure_ascii=False) + "\n"
    # Self-check before touching disk.
    reparsed = json.loads(new_text)
    if not isinstance(reparsed, dict):
        raise ConfigError("internal error: rendered JSON is not an object")
    if remove:
        if server_name in reparsed.get("mcpServers", {}):
            raise ConfigError("internal error: server entry still present after removal")
    else:
        if reparsed.get("mcpServers", {}).get(server_name) != entry:
            raise ConfigError("internal error: server entry differs after render")
    changed = new_text != existing_text
    return new_text, changed


def process_json_client(label, path, server_name, entry, remove, dry_run):
    path = resolve_config_path(path)
    try:
        existing_text = read_existing_text(path)
        new_text, changed = transform_json_text(
            existing_text, server_name, entry, remove
        )
    except ConfigError as exc:
        print(f"[{label}] error: {path}: {exc}", file=sys.stderr)
        return False

    if not changed:
        report_change(label, path, "unchanged", dry_run)
        return True

    action = "remove" if remove else ("create" if existing_text is None else "update")
    if dry_run:
        report_change(label, path, action, dry_run=True)
        if existing_text is None:
            for line in new_text.splitlines():
                print(f"  {line}")
        else:
            print_diff(path, existing_text, new_text)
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


def transform_codex_text(existing_text, server_name, command, env, remove):
    if existing_text is None or existing_text.strip() == "":
        existing_text = ""
    lines, blocks, is_managed = _scan_codex_blocks(existing_text, server_name)

    kept_lines = []
    removed_any = False
    for block in blocks:
        if is_managed(block["header"]):
            removed_any = True
            continue
        kept_lines.extend(lines[block["start"] : block["end"]])

    while kept_lines and kept_lines[-1].strip() == "":
        kept_lines.pop()

    if remove:
        if not removed_any:
            return existing_text, False
        result_lines = kept_lines
    else:
        block_text = render_codex_block(server_name, command, env)
        result_lines = list(kept_lines)
        if result_lines:
            result_lines.append("")
        result_lines.extend(block_text.rstrip("\n").splitlines())

    new_text = "\n".join(result_lines) + ("\n" if result_lines else "")

    _validate_codex_rendered(new_text, server_name, command, env, remove)
    changed = new_text != existing_text
    return new_text, changed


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
        else:
            entry = servers.get(server_name)
            if not isinstance(entry, dict) or entry.get("command") != command:
                raise ConfigError("internal error: codex entry command mismatch after render")
            if entry.get("args") != []:
                raise ConfigError("internal error: codex entry args mismatch after render")
            expected_env = env if env else None
            actual_env = entry.get("env")
            if expected_env is not None and actual_env != expected_env:
                raise ConfigError("internal error: codex entry env mismatch after render")
            if expected_env is None and actual_env not in (None, {}):
                raise ConfigError("internal error: unexpected codex entry env after render")
        return

    # Minimal structural guard for Python versions without tomllib.
    if new_text.count("[[") != 0 and "[[mcp_servers]]" in new_text:
        raise ConfigError("internal error: unexpected array table in rendered TOML")
    if not remove and f"[mcp_servers.{server_name}]" not in new_text:
        raise ConfigError("internal error: rendered TOML missing server header")


def process_codex_client(path, server_name, command, env, remove, dry_run):
    path = resolve_config_path(path)
    try:
        existing_text = read_existing_text(path)
        new_text, changed = transform_codex_text(
            existing_text, server_name, command, env, remove
        )
    except ConfigError as exc:
        print(f"[codex] error: {path}: {exc}", file=sys.stderr)
        return False

    if not changed:
        report_change("codex", path, "unchanged", dry_run)
        return True

    action = "remove" if remove else ("create" if existing_text is None else "update")
    if dry_run:
        report_change("codex", path, action, dry_run=True)
        if existing_text is None:
            for line in new_text.splitlines():
                print(f"  {line}")
        else:
            print_diff(path, existing_text, new_text)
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
