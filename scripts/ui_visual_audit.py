#!/usr/bin/env python3
"""Automated UI delivery & visual layout regression audit for wx-todo-studio.

Serves the built frontend (`app/dist`) via `pnpm preview`, captures all 10
required windows/states with Playwright Chromium at 2x DPI, and fails non-zero
on any:
- console error or uncaught pageerror
- missing expected view button / tab / modal element (never silently skipped)
- fewer or more than the 10 required views
- a narrow viewport that failed to navigate back to the task workspace
- horizontal document/body overflow
- clipped button text or offscreen interactive control

Usage:
  python3 scripts/ui_visual_audit.py
  UI_AUDIT_OUT_DIR=/tmp/shots python3 scripts/ui_visual_audit.py
"""

from __future__ import annotations

import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT_DIR = Path(__file__).resolve().parent.parent
APP_DIR = ROOT_DIR / "app"

EXPECTED_VIEWS = [
    "01_main_todos",
    "02_main_narrow",
    "03_main_cmdk",
    "04_main_context",
    "05a_settings_wechat",
    "05b_settings_ai",
    "05c_settings_sync",
    "05d_settings_system",
    "06_float",
    "07_pill",
]


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def _audit_dom(page, label: str) -> dict:
    return page.evaluate(
        """(label) => {
          const docOverflow = document.documentElement.scrollWidth - document.documentElement.clientWidth;
          const bodyOverflow = document.body.scrollWidth - document.body.clientWidth;
          const clippedButtons = [];
          for (const btn of document.querySelectorAll('button')) {
            const r = btn.getBoundingClientRect();
            if (r.width === 0 || r.height === 0) continue;
            const cs = getComputedStyle(btn);
            if (cs.visibility === 'hidden' || cs.display === 'none') continue;
            if (btn.scrollWidth > btn.clientWidth + 2 && cs.overflowX !== 'visible') {
              clippedButtons.push({
                text: (btn.innerText || btn.getAttribute('aria-label') || '').trim().slice(0, 30),
                sw: Math.round(btn.scrollWidth),
                cw: Math.round(btn.clientWidth),
              });
            }
          }
          const offscreen = [];
          const vw = window.innerWidth;
          for (const el of document.querySelectorAll('button, input, select')) {
            const r = el.getBoundingClientRect();
            if (r.width === 0 || r.height === 0) continue;
            const cs = getComputedStyle(el);
            if (cs.visibility === 'hidden' || cs.display === 'none') continue;
            if (r.right > vw + 2) {
              offscreen.push({
                tag: el.tagName,
                text: (el.innerText || el.getAttribute('placeholder') || el.getAttribute('aria-label') || '').trim().slice(0, 30),
                right: Math.round(r.right),
                vw,
              });
            }
          }
          return {
            label,
            viewport: { w: window.innerWidth, h: window.innerHeight },
            docOverflow,
            bodyOverflow,
            clippedButtons: clippedButtons.slice(0, 12),
            offscreen: offscreen.slice(0, 12),
            taskCards: document.querySelectorAll('.qq-task-card').length,
            hasTaskWorkspace: Boolean(document.querySelector('.qq-paper')),
            hasSettings: Boolean(document.querySelector('.qq-settings')),
          };
        }""",
        label,
    )


def main() -> int:
    try:
        from playwright.sync_api import sync_playwright
    except ImportError:
        print("ui_visual_audit: playwright not installed in this Python interpreter", file=sys.stderr)
        return 2

    if not (APP_DIR / "dist" / "index.html").is_file():
        print("ui_visual_audit: app/dist missing; run `cd app && pnpm build` first", file=sys.stderr)
        return 2

    explicit_out = os.environ.get("UI_AUDIT_OUT_DIR", "").strip()
    temp_dir = None
    if explicit_out:
        out_dir = Path(explicit_out)
        out_dir.mkdir(parents=True, exist_ok=True)
    else:
        temp_dir = Path(tempfile.mkdtemp(prefix="wx-todo-ui-audit-"))
        out_dir = temp_dir

    port = _free_port()
    base_url = f"http://127.0.0.1:{port}"
    srv = subprocess.Popen(
        ["pnpm", "preview", "--host", "127.0.0.1", "--port", str(port), "--strictPort"],
        cwd=str(APP_DIR),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    report: dict = {"console_errors": [], "page_errors": [], "views": [], "missing": [], "out_dir": str(out_dir)}
    try:
        deadline = time.time() + 10.0
        while time.time() < deadline:
            try:
                with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                    break
            except OSError:
                time.sleep(0.15)

        with sync_playwright() as p:
            browser = p.chromium.launch()
            ctx = browser.new_context(device_scale_factor=2)

            def open_view(route: str, w: int, h: int):
                page = ctx.new_page()
                page.set_viewport_size({"width": w, "height": h})
                page.on(
                    "console",
                    lambda msg: report["console_errors"].append(f"[{route}] {msg.type}: {msg.text}")
                    if msg.type == "error"
                    else None,
                )
                page.on("pageerror", lambda err: report["page_errors"].append(f"[{route}] {err}"))
                page.goto(f"{base_url}/{route}", wait_until="networkidle")
                page.wait_for_timeout(400)
                return page

            def require_click(page, selector: str, desc: str) -> bool:
                locator = page.locator(selector).first
                try:
                    locator.wait_for(state="visible", timeout=4000)
                    locator.click()
                    return True
                except Exception:
                    report["missing"].append(f"{desc} ({selector})")
                    return False

            def wait_detached(page, selector: str, desc: str) -> None:
                try:
                    page.wait_for_selector(selector, state="hidden", timeout=3500)
                except Exception:
                    report["missing"].append(f"{desc} did not close ({selector})")

            p1 = open_view("#/main", 1160, 740)
            try:
                p1.wait_for_selector(".qq-task-card", timeout=5000)
            except Exception:
                report["missing"].append("01_main_todos task cards")
            p1.screenshot(path=str(out_dir / "01_main_todos.png"))
            report["views"].append(_audit_dom(p1, "01_main_todos"))

            p1.keyboard.press("Control+k")
            try:
                p1.wait_for_selector(".qq-cmdk", timeout=3000)
            except Exception:
                report["missing"].append("03_main_cmdk dialog")
            p1.wait_for_timeout(250)
            p1.screenshot(path=str(out_dir / "03_main_cmdk.png"))
            report["views"].append(_audit_dom(p1, "03_main_cmdk"))
            p1.keyboard.press("Escape")
            wait_detached(p1, ".qq-cmdk", "03_main_cmdk")

            if require_click(p1, "button:has-text('查看原话')", "04_main_context trigger"):
                try:
                    p1.wait_for_selector(".qq-context-modal", timeout=4000)
                except Exception:
                    report["missing"].append("04_main_context modal")
                p1.wait_for_timeout(350)
                p1.screenshot(path=str(out_dir / "04_main_context.png"))
                report["views"].append(_audit_dom(p1, "04_main_context"))
                p1.keyboard.press("Escape")
                wait_detached(p1, ".qq-context-modal", "04_main_context")

            if require_click(p1, ".qq-toolbar__item[data-action='sync-settings']", "05a_settings_wechat button"):
                try:
                    p1.wait_for_selector(".qq-settings", timeout=4000)
                except Exception:
                    report["missing"].append("05a_settings_wechat settings view")
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05a_settings_wechat.png"))
                report["views"].append(_audit_dom(p1, "05a_settings_wechat"))

            if require_click(p1, ".qq-toolbar__item[data-action='ai-settings']", "05b_settings_ai button"):
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05b_settings_ai.png"))
                report["views"].append(_audit_dom(p1, "05b_settings_ai"))

            if require_click(p1, "[data-settings-tab='sync']", "05c_settings_sync tab"):
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05c_settings_sync.png"))
                report["views"].append(_audit_dom(p1, "05c_settings_sync"))

            if require_click(p1, "[data-settings-tab='system']", "05d_settings_system tab"):
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05d_settings_system.png"))
                report["views"].append(_audit_dom(p1, "05d_settings_system"))

                # Verify the AI MCP setup card (collapsed + expanded prompt preview)
                # while keeping the 10-view invariant intact.
                mcp_audit = {"present": False, "buttons": 0, "collapsed": None, "expanded": None}
                report["mcp_setup"] = mcp_audit
                card = p1.locator('[data-testid="mcp-setup-card"]').first
                try:
                    card.wait_for(state="visible", timeout=3000)
                    mcp_audit["present"] = True
                except Exception:
                    report["missing"].append(
                        '05d_settings_system MCP setup card ([data-testid="mcp-setup-card"])'
                    )
                if mcp_audit["present"]:
                    buttons = card.locator(".qq-mcp-actions button")
                    mcp_audit["buttons"] = buttons.count()
                    if mcp_audit["buttons"] < 2:
                        report["missing"].append(
                            f"05d_settings_system MCP action buttons (expected 2, got {mcp_audit['buttons']})"
                        )
                    mcp_audit["collapsed"] = _audit_dom(p1, "05d_settings_system_mcp_collapsed")
                    summary = card.locator(".qq-mcp-details summary").first
                    try:
                        summary.wait_for(state="visible", timeout=3000)
                        summary.click()
                        p1.wait_for_timeout(180)
                        mcp_audit["expanded"] = _audit_dom(p1, "05d_settings_system_mcp_expanded")
                        p1.screenshot(path=str(out_dir / "05d_settings_system_mcp_expanded.png"))
                        # Close again so the following view navigation starts collapsed.
                        summary.click()
                        p1.wait_for_timeout(80)
                    except Exception:
                        report["missing"].append("05d_settings_system MCP prompt details summary")

            # Navigate back to the task workspace (never silently screenshot Settings).
            if require_click(p1, ".qq-toolbar__item[data-action='tasks']", "02_main_narrow tasks toolbar button"):
                try:
                    p1.wait_for_selector(".qq-paper", timeout=4000)
                except Exception:
                    report["missing"].append("02_main_narrow task workspace")
            if require_click(p1, "[data-quickview='all']", "02_main_narrow all-tasks quick view"):
                p1.wait_for_timeout(150)
            try:
                p1.wait_for_selector(".qq-task-card", timeout=4000)
            except Exception:
                report["missing"].append("02_main_narrow task cards")
            p1.set_viewport_size({"width": 980, "height": 640})
            p1.wait_for_timeout(300)
            p1.screenshot(path=str(out_dir / "02_main_narrow.png"))
            narrow = _audit_dom(p1, "02_main_narrow")
            report["views"].append(narrow)
            if narrow.get("taskCards", 0) <= 0:
                report["missing"].append("02_main_narrow rendered zero .qq-task-card")
            if narrow.get("hasSettings"):
                report["missing"].append("02_main_narrow unexpectedly rendered settings")
            p1.close()

            p2 = open_view("#/float", 380, 600)
            try:
                p2.wait_for_selector(".qq-fb-task", timeout=5000)
            except Exception:
                report["missing"].append("06_float task list")
            p2.screenshot(path=str(out_dir / "06_float.png"))
            report["views"].append(_audit_dom(p2, "06_float"))
            p2.close()

            p3 = open_view("#/pill", 148, 42)
            try:
                p3.wait_for_selector(".qq-pill", timeout=5000)
            except Exception:
                report["missing"].append("07_pill capsule")
            p3.screenshot(path=str(out_dir / "07_pill.png"))
            report["views"].append(_audit_dom(p3, "07_pill"))
            p3.close()

            browser.close()
    finally:
        srv.terminate()
        try:
            srv.wait(timeout=3)
        except Exception:
            srv.kill()

    failures: list[str] = []
    if report["console_errors"]:
        failures.append(f"console_errors={len(report['console_errors'])}")
    if report["page_errors"]:
        failures.append(f"page_errors={len(report['page_errors'])}")
    if report["missing"]:
        failures.append("missing=" + ",".join(report["missing"]))

    labels = [v["label"] for v in report["views"]]
    if len(report["views"]) != len(EXPECTED_VIEWS):
        failures.append(f"expected {len(EXPECTED_VIEWS)} views, got {len(report['views'])}")
    missing_views = [label for label in EXPECTED_VIEWS if label not in labels]
    if missing_views:
        failures.append("missing_views=" + ",".join(missing_views))

    v01 = next((v for v in report["views"] if v["label"] == "01_main_todos"), None)
    v02 = next((v for v in report["views"] if v["label"] == "02_main_narrow"), None)
    if v01 is not None and v02 is not None:
        if v01["viewport"] == v02["viewport"]:
            failures.append(f"01/02 viewport did not change ({v01['viewport']})")
        if v01["viewport"] != {"w": 1160, "h": 740}:
            failures.append(f"01_main_todos viewport mismatch: {v01['viewport']}")
        if v02["viewport"] != {"w": 980, "h": 640}:
            failures.append(f"02_main_narrow viewport mismatch: {v02['viewport']}")
        for v in (v01, v02):
            if not v.get("hasTaskWorkspace"):
                failures.append(f"{v['label']}: missing .qq-paper task workspace")
            if v.get("hasSettings"):
                failures.append(f"{v['label']}: rendered .qq-settings instead of task workspace")
            if v.get("taskCards", 0) <= 0:
                failures.append(f"{v['label']}: .qq-task-card count is 0")
    else:
        failures.append("01_main_todos or 02_main_narrow view missing")

    for v in report["views"]:
        if v["docOverflow"] > 0 or v["bodyOverflow"] > 0:
            failures.append(f"{v['label']}: overflow doc={v['docOverflow']} body={v['bodyOverflow']}")
        if v["clippedButtons"]:
            failures.append(f"{v['label']}: clippedButtons={len(v['clippedButtons'])}")
        if v["offscreen"]:
            failures.append(f"{v['label']}: offscreen={len(v['offscreen'])}")

    mcp_audit = report.get("mcp_setup") or {}
    if mcp_audit.get("present"):
        for key in ("collapsed", "expanded"):
            audit = mcp_audit.get(key)
            if not audit:
                failures.append(f"05d_settings_system MCP {key} audit missing")
                continue
            if audit["docOverflow"] > 0 or audit["bodyOverflow"] > 0:
                failures.append(
                    f"{audit['label']}: overflow doc={audit['docOverflow']} body={audit['bodyOverflow']}"
                )
            if audit["clippedButtons"]:
                failures.append(f"{audit['label']}: clippedButtons={len(audit['clippedButtons'])}")
            if audit["offscreen"]:
                failures.append(f"{audit['label']}: offscreen={len(audit['offscreen'])}")

    print(json.dumps(report, ensure_ascii=False, indent=2))
    if temp_dir is not None and not failures:
        shutil.rmtree(temp_dir, ignore_errors=True)
    if failures:
        print("ui_visual_audit: FAILED -> " + "; ".join(failures), file=sys.stderr)
        return 1
    print(f"ui_visual_audit: PASS ({len(report['views'])} views, 0 errors, 0 overflow, 0 clipping)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
