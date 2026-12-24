#!/usr/bin/env python3
"""Automated UI delivery & visual layout regression audit for wx-todo-studio.

Serves the built frontend (`app/dist`) via `pnpm preview`, captures all 7 core
windows/states with Playwright Chromium at 2x DPI, and fails non-zero on any:
- console error or uncaught pageerror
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
    report: dict = {"console_errors": [], "page_errors": [], "views": [], "out_dir": str(out_dir)}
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

            p1 = open_view("#/main", 1160, 740)
            p1.screenshot(path=str(out_dir / "01_main_todos.png"))
            report["views"].append(_audit_dom(p1, "01_main_todos"))

            p1.keyboard.press("Control+k")
            p1.wait_for_timeout(250)
            p1.screenshot(path=str(out_dir / "03_main_cmdk.png"))
            report["views"].append(_audit_dom(p1, "03_main_cmdk"))
            p1.keyboard.press("Escape")
            p1.wait_for_timeout(200)

            ctx_btn = p1.locator("button:has-text('查看原话')").first
            if ctx_btn.count() > 0:
                ctx_btn.click()
                p1.wait_for_timeout(350)
                p1.screenshot(path=str(out_dir / "04_main_context.png"))
                report["views"].append(_audit_dom(p1, "04_main_context"))
                p1.keyboard.press("Escape")
                p1.wait_for_timeout(200)

            sync_set_btn = p1.locator(".qq-toolbar__item[data-action='sync-settings']").first
            if sync_set_btn.count() > 0:
                sync_set_btn.click()
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05a_settings_wechat.png"))
                report["views"].append(_audit_dom(p1, "05a_settings_wechat"))

            ai_set_btn = p1.locator(".qq-toolbar__item[data-action='ai-settings']").first
            if ai_set_btn.count() > 0:
                ai_set_btn.click()
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05b_settings_ai.png"))
                report["views"].append(_audit_dom(p1, "05b_settings_ai"))

            sync_tab_btn = p1.locator("[data-settings-tab='sync']").first
            if sync_tab_btn.count() > 0:
                sync_tab_btn.click()
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05c_settings_sync.png"))
                report["views"].append(_audit_dom(p1, "05c_settings_sync"))

            sys_tab_btn = p1.locator("[data-settings-tab='system']").first
            if sys_tab_btn.count() > 0:
                sys_tab_btn.click()
                p1.wait_for_timeout(300)
                p1.screenshot(path=str(out_dir / "05d_settings_system.png"))
                report["views"].append(_audit_dom(p1, "05d_settings_system"))

            todo_btn = p1.locator("button:has-text('日常待办'), button:has-text('全部待办')").first
            if todo_btn.count() > 0:
                todo_btn.click()
                p1.wait_for_timeout(200)
            p1.set_viewport_size({"width": 980, "height": 640})
            p1.wait_for_timeout(300)
            p1.screenshot(path=str(out_dir / "02_main_narrow.png"))
            report["views"].append(_audit_dom(p1, "02_main_narrow"))
            p1.close()

            p2 = open_view("#/float", 380, 600)
            p2.screenshot(path=str(out_dir / "06_float.png"))
            report["views"].append(_audit_dom(p2, "06_float"))
            p2.close()

            p3 = open_view("#/pill", 148, 42)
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
    for v in report["views"]:
        if v["docOverflow"] > 0 or v["bodyOverflow"] > 0:
            failures.append(f"{v['label']}: overflow doc={v['docOverflow']} body={v['bodyOverflow']}")
        if v["clippedButtons"]:
            failures.append(f"{v['label']}: clippedButtons={len(v['clippedButtons'])}")
        if v["offscreen"]:
            failures.append(f"{v['label']}: offscreen={len(v['offscreen'])}")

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
