#!/usr/bin/env python3
"""Apple-grade motion & interaction regression audit for wx-todo-studio.

Serves the built frontend (`app/dist`) via `pnpm preview`, drives Playwright
Chromium at 2x DPI, and fails non-zero on any regression across:

1. Zero layout-thrashing CSS transitions / GPU scaleX fills / no box-shadow pulse.
2. Dual frame-time benchmarks (warm-up + 3 measured runs, median P95 <= 20ms):
   - A: 50-card task list with completion toggles + sort switches (active FLIP).
   - B: 120-card long list with smooth scrolling + completion toggles.
3. Interruptibility & state continuity (CommandPalette rapid reopen, Settings
   sliding indicator, bucket collapse/expand, delete -> undo timer -> Ctrl+Z).
4. Reduced-motion context (0 console errors, 0 overflow, 0 clipping).
5. Light + Dark x 6 viewports matrix with dark luminance guard + key PNGs.
6. Settings → System AI MCP setup card (collapsed + expanded prompt preview
   with a long injected path) in light + dark across 1160×740, 980×640 and
   390×844 with zero overflow/clipping and zero console errors.
7. v2.0 dismiss feedback dialog (both folds expanded + long title/chat/reason),
   independent feedback manager mount/clipping, dark button contrast, persistent
   UndoBar timing/expiry, IME composition guard and reduced-motion audit across
   1160×740, 980×640 and 390×844 in light + dark.

Strict mode (default) requires every element and check. `--pre-merge` is ONLY
for Worker #3's isolated branch check and explicitly skips three Worker #2
owned assertions (SettingsTab `.qq-slide-indicator`, `.qq-undo-bar__timer`,
and `data-scale-fill` on `.qq-sync-strip__fill`), printing SKIP lines.

Usage:
  python3 scripts/ui_motion_audit.py
  python3 scripts/ui_motion_audit.py --pre-merge
  UI_MOTION_OUT_DIR=/tmp/motion-shots python3 scripts/ui_motion_audit.py
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import socket
import statistics
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT_DIR = Path(__file__).resolve().parent.parent
APP_DIR = ROOT_DIR / "app"

P95_LIMIT_MS = 20.0
DARK_LUMINANCE_MAX = 80.0

LAYOUT_TRANSITION_PROPS = {
    "width",
    "height",
    "top",
    "left",
    "right",
    "bottom",
    "margin",
    "margin-top",
    "margin-right",
    "margin-bottom",
    "margin-left",
    "padding",
    "padding-top",
    "padding-right",
    "padding-bottom",
    "padding-left",
    "inline-size",
    "block-size",
}

MATRIX_VIEWPORTS = [
    ("1440x900", 1440, 900, "#/main", "main"),
    ("1160x740", 1160, 740, "#/main", "main"),
    ("980x640", 980, 640, "#/main", "main"),
    ("390x844", 390, 844, "#/main", "main"),
    ("380x600", 380, 600, "#/float", "float"),
    ("148x42", 148, 42, "#/pill", "pill"),
]

KEY_PNGS = {
    ("light", "1440x900"): "light_1440.png",
    ("dark", "1160x740"): "dark_1160.png",
    ("dark", "980x640"): "dark_980.png",
    ("light", "390x844"): "light_390_mobile.png",
    ("dark", "390x844"): "dark_390_mobile.png",
    ("dark", "380x600"): "dark_float.png",
}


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


INSPECT_CSS_JS = """(selectors) => {
  const out = {};
  for (const sel of selectors) {
    const all = Array.from(document.querySelectorAll(sel));
    const visible = all.filter((el) => {
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      return r.width > 0 && r.height > 0 && cs.display !== 'none' && cs.visibility !== 'hidden';
    });
    const sample = visible.length ? visible : all;
    out[sel] = {
      total: all.length,
      visible: visible.length,
      samples: sample.slice(0, 4).map((el) => {
        const cs = getComputedStyle(el);
        return {
          transitionProperty: cs.transitionProperty,
          transitionDuration: cs.transitionDuration,
          scaleFill: el.getAttribute('data-scale-fill'),
          inlineTransform: el.style.transform || '',
          inlineWidth: el.style.width || '',
        };
      }),
    };
  }
  const keyframes = [];
  const walk = (rules) => {
    if (!rules) return;
    for (const rule of Array.from(rules)) {
      if (!rule) continue;
      if (rule.type === 7 || (typeof CSSKeyframesRule !== 'undefined' && rule instanceof CSSKeyframesRule)) {
        if (rule.name && rule.name.startsWith('qq-pulse')) {
          const frames = Array.from(rule.cssRules || []).map((frame) => ({
            key: frame.keyText,
            boxShadow: (frame.style && frame.style.boxShadow) || '',
            css: frame.cssText || '',
          }));
          keyframes.push({ name: rule.name, frames });
        }
      } else if (rule.cssRules) {
        try { walk(rule.cssRules); } catch (e) {}
      }
    }
  };
  for (const sheet of Array.from(document.styleSheets)) {
    try { walk(sheet.cssRules); } catch (e) {}
  }
  return { selectors: out, keyframes };
}"""


SURFACE_BG_JS = """(selectors) => {
  const parse = (str) => {
    const out = [];
    const re = /rgba?\\(\\s*([\\d.]+)[,\\s]+([\\d.]+)[,\\s]+([\\d.]+)(?:[,\\s/]+([\\d.]+))?\\s*\\)/g;
    let m;
    while ((m = re.exec(str || ''))) {
      const alpha = m[4] === undefined ? 1 : parseFloat(m[4]);
      out.push([parseFloat(m[1]), parseFloat(m[2]), parseFloat(m[3]), alpha]);
    }
    return out;
  };
  const results = [];
  for (const sel of selectors) {
    const el = document.querySelector(sel);
    if (!el) { results.push({ selector: sel, found: false }); continue; }
    const rect = el.getBoundingClientRect();
    if (rect.width === 0 || rect.height === 0) {
      results.push({ selector: sel, found: false, reason: 'zero-size' });
      continue;
    }
    const cs = getComputedStyle(el);
    let colors = parse(cs.backgroundColor).filter((c) => c[3] > 0.05);
    let source = 'backgroundColor';
    if (!colors.length) {
      colors = parse(cs.backgroundImage).filter((c) => c[3] > 0.05);
      source = 'backgroundImage';
    }
    if (!colors.length) {
      results.push({
        selector: sel,
        found: true,
        source: null,
        backgroundColor: cs.backgroundColor,
        backgroundImage: (cs.backgroundImage || '').slice(0, 160),
      });
      continue;
    }
    let r, g, b;
    if (source === 'backgroundColor') {
      [r, g, b] = colors[0];
    } else {
      r = colors.reduce((sum, c) => sum + c[0], 0) / colors.length;
      g = colors.reduce((sum, c) => sum + c[1], 0) / colors.length;
      b = colors.reduce((sum, c) => sum + c[2], 0) / colors.length;
    }
    results.push({
      selector: sel,
      found: true,
      source,
      rgb: [Math.round(r), Math.round(g), Math.round(b)],
      avg: Math.round(((r + g + b) / 3) * 100) / 100,
      backgroundColor: cs.backgroundColor,
      backgroundImage: (cs.backgroundImage || '').slice(0, 160),
    });
  }
  return results;
}"""


TRANSPARENCY_AUDIT_JS = """({scheme, kind}) => {
  const root = document.documentElement;
  const expectedStops = {
    dark: { main: 'rgb(28, 46, 69)', float: 'rgb(27, 44, 66)', pill: 'rgb(27, 44, 66)' },
    light: { main: 'rgb(220, 240, 255)', float: 'rgb(217, 236, 255)', pill: 'rgb(217, 236, 255)' },
  };
  const expectedStop = (expectedStops[scheme] || {})[kind] || '';
  const previewBodyBgImage = getComputedStyle(document.body).backgroundImage || '';
  const parseStops = (str) => {
    const out = [];
    const re = /rgba?\\(\\s*([\\d.]+)[,\\s]+([\\d.]+)[,\\s]+([\\d.]+)(?:[,\\s/]+([\\d.]+))?\\s*\\)/g;
    let m;
    while ((m = re.exec(str || ''))) {
      out.push([parseFloat(m[1]), parseFloat(m[2]), parseFloat(m[3])]);
    }
    return out;
  };
  const previewStops = parseStops(previewBodyBgImage);
  const preview = {
    hasPreviewClass: root.classList.contains('is-browser-preview'),
    windowAttr: root.dataset.window || '',
    effectiveScheme: root.dataset.effectiveScheme || '',
    bodyBackgroundImage: previewBodyBgImage,
    expectedStop,
    isRadialGradient: previewBodyBgImage.includes('radial-gradient'),
    matchedExpectedStop: Boolean(expectedStop) && previewBodyBgImage.includes(expectedStop),
    stops: previewStops,
    avgStopLuminance: previewStops.length
      ? Math.round(
          (previewStops.reduce((sum, c) => sum + (c[0] + c[1] + c[2]) / 3, 0) / previewStops.length) * 100
        ) / 100
      : null,
  };

  const nodes = [
    ['html', document.documentElement],
    ['body', document.body],
    ['#root', document.getElementById('root')],
  ];
  if (kind === 'pill') {
    nodes.push(['.qq-pill-page', document.querySelector('.qq-pill-page')]);
    nodes.push(['.qq-pill-root', document.querySelector('.qq-pill-root')]);
  }
  if (kind === 'float') {
    nodes.push(['.qq-float-root', document.querySelector('.qq-float-root')]);
    nodes.push(['.qq-float-scaler', document.querySelector('.qq-float-scaler')]);
  }

  const hadPreview = root.classList.contains('is-browser-preview');
  const nonPreviewNodes = [];
  try {
    root.classList.remove('is-browser-preview');
    void document.body.getBoundingClientRect();
    for (const [selector, el] of nodes) {
      if (!el) {
        nonPreviewNodes.push({ selector, found: false, backgroundColor: null, backgroundImage: null });
        continue;
      }
      void el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      nonPreviewNodes.push({
        selector,
        found: true,
        backgroundColor: cs.backgroundColor,
        backgroundImage: cs.backgroundImage,
      });
    }
  } finally {
    if (hadPreview) root.classList.add('is-browser-preview');
  }
  return { preview, hadPreview, nonPreviewNodes };
}"""


SEED_TASKS_JS = """(count) => {
  const KEY = 'wx-todo-studio:mock:v2';
  const raw = localStorage.getItem(KEY);
  if (!raw) return { ok: false, reason: 'mock state not found' };
  const state = JSON.parse(raw);
  const now = Date.now();
  const priorities = ['high', 'normal', 'low'];
  const tasks = Array.from({ length: count }, (_, i) => {
    const deadline = new Date(now + ((i % 12) - 3) * 86400000 + (i % 7) * 3600000).toISOString();
    const created = new Date(now - i * 60000).toISOString();
    const isWechat = i % 3 === 0;
    return {
      id: 'tsk_bench_' + String(i).padStart(3, '0'),
      title: '性能基准任务 ' + (i + 1) + ' · ' + (isWechat ? '微信群通知' : '手动待办'),
      detail: i % 4 === 0 ? '用于帧时间基准测试的详情文本' : '',
      status: 'todo',
      priority: priorities[i % 3],
      platform: isWechat ? 'wechat' : 'manual',
      chatId: isWechat ? 'mock_chat_bench' : null,
      chatName: isWechat ? '性能测试群' : null,
      senderName: isWechat ? '测试同学' : null,
      deadline,
      deadlineRaw: '明天 18:00',
      leadDays: 0,
      leadDeadline: null,
      urgency: null,
      createdAt: created,
      updatedAt: created,
      completedAt: null,
    };
  });
  state.tasks = tasks;
  localStorage.setItem(KEY, JSON.stringify(state));
  return { ok: true, count: tasks.length };
}"""


def _prop_tokens(transition_property: str) -> list[str]:
    return [token.strip().lower() for token in (transition_property or "").split(",") if token.strip()]


def _durations(transition_duration: str) -> list[float]:
    values: list[float] = []
    for token in (transition_duration or "").split(","):
        token = token.strip().lower()
        if not token:
            continue
        try:
            if token.endswith("ms"):
                values.append(float(token[:-2]) / 1000.0)
            elif token.endswith("s"):
                values.append(float(token[:-1]))
            else:
                values.append(float(token))
        except ValueError:
            values.append(0.0)
    return values or [0.0]


def _has_active_duration(transition_duration: str) -> bool:
    return any(value > 0.00001 for value in _durations(transition_duration))


def _open_page(ctx, base_url, route, width, height, label, console_errors, page_errors, wait_selector=None, timeout=8000):
    page = ctx.new_page()
    page.set_viewport_size({"width": width, "height": height})
    page.on(
        "console",
        lambda msg: console_errors.append(f"[{label}] {msg.type}: {msg.text}") if msg.type == "error" else None,
    )
    page.on("pageerror", lambda err: page_errors.append(f"[{label}] {err}"))
    page.goto(f"{base_url}/{route}", wait_until="networkidle")
    if wait_selector:
        page.wait_for_selector(wait_selector, timeout=timeout)
    return page


# ---------------------------------------------------------------------------
# 1. Zero layout-thrashing CSS transition audit
# ---------------------------------------------------------------------------


def run_css_transition_audit(browser, base_url: str, report: dict, failures: list[str], pre_merge: bool) -> None:
    print("ui_motion_audit: [1/5] CSS transition / GPU fill audit")
    ctx = browser.new_context(device_scale_factor=2)
    checks: dict = {"selectors": {}, "keyframes": [], "skipped": []}
    report["css_checks"] = checks
    try:
        page = _open_page(
            ctx,
            base_url,
            "#/main",
            1160,
            740,
            "css_audit",
            report["console_errors"],
            report["page_errors"],
            wait_selector=".qq-task-card",
        )
        page.wait_for_timeout(350)
        base_selectors = [".qq-progress__fill", ".qq-check", ".qq-btn", ".qq-task-card"]
        base_result = page.evaluate(INSPECT_CSS_JS, base_selectors)
        checks["selectors"].update(base_result["selectors"])
        checks["keyframes"] = base_result["keyframes"]

        # Trigger a sync so toolbar + workspace progress fills exist.
        sync_btn = page.locator(".qq-toolbar__item[data-action='sync']").first
        sync_btn.wait_for(state="visible", timeout=4000)
        sync_btn.click()
        page.wait_for_selector(".qq-toolbar__progress-fill", state="attached", timeout=6000)
        page.wait_for_selector(".qq-sync-strip__fill", state="attached", timeout=6000)
        page.wait_for_timeout(140)
        sync_result = page.evaluate(INSPECT_CSS_JS, [".qq-toolbar__progress-fill", ".qq-sync-strip__fill"])
        checks["selectors"].update(sync_result["selectors"])
        for kf in sync_result["keyframes"]:
            if kf["name"] not in {entry["name"] for entry in checks["keyframes"]}:
                checks["keyframes"].append(kf)
        try:
            page.wait_for_selector(".qq-toolbar__progress", state="hidden", timeout=8000)
        except Exception:
            failures.append("css_audit: toolbar sync progress never completed")

        # Settings sync tab exposes the real switch controls.
        settings_btn = page.locator(".qq-toolbar__item[data-action='sync-settings']").first
        settings_btn.wait_for(state="visible", timeout=4000)
        settings_btn.click()
        page.wait_for_selector(".qq-settings", state="visible", timeout=5000)
        page.locator("[data-settings-tab='sync']").first.click()
        page.wait_for_selector(".qq-switch", state="attached", timeout=5000)
        page.wait_for_timeout(250)
        switch_result = page.evaluate(INSPECT_CSS_JS, [".qq-switch", ".qq-switch__thumb", ".qq-btn"])
        checks["selectors"].update(switch_result["selectors"])
        page.close()
    finally:
        ctx.close()

    # Evaluate progress fills: no width/layout transition, GPU transform required.
    for sel in [".qq-progress__fill", ".qq-toolbar__progress-fill", ".qq-sync-strip__fill"]:
        entry = checks["selectors"].get(sel)
        if not entry or entry.get("total", 0) == 0 or not entry.get("samples"):
            failures.append(f"css_audit: required element missing {sel}")
            continue
        for sample in entry["samples"]:
            tokens = _prop_tokens(sample["transitionProperty"])
            active = _has_active_duration(sample["transitionDuration"])
            if "width" in tokens or "inline-size" in tokens or (active and "all" in tokens):
                failures.append(f"css_audit: {sel} animates width ({sample['transitionProperty']})")
            if "transform" not in tokens:
                failures.append(f"css_audit: {sel} missing GPU transform transition ({sample['transitionProperty']})")
            if sel == ".qq-sync-strip__fill" and pre_merge:
                msg = "SKIP (pre-merge): .qq-sync-strip__fill data-scale-fill / inline scaleX (Worker #2)"
                if msg not in report["skipped"]:
                    print(f"ui_motion_audit: {msg}")
                    checks["skipped"].append(msg)
                    report["skipped"].append(msg)
                continue
            if sample["scaleFill"] != "true":
                failures.append(f"css_audit: {sel} missing data-scale-fill=true")
            if "scaleX(" not in sample["inlineTransform"]:
                failures.append(f"css_audit: {sel} missing inline scaleX transform ({sample['inlineTransform']!r})")
            if sample["inlineWidth"]:
                failures.append(f"css_audit: {sel} still has inline width {sample['inlineWidth']!r}")

    for sel in [".qq-switch", ".qq-switch__thumb", ".qq-check", ".qq-btn", ".qq-task-card"]:
        entry = checks["selectors"].get(sel)
        if not entry or entry.get("total", 0) == 0 or not entry.get("samples"):
            failures.append(f"css_audit: required element missing {sel}")
            continue
        for sample in entry["samples"]:
            tokens = _prop_tokens(sample["transitionProperty"])
            active = _has_active_duration(sample["transitionDuration"])
            bad = [token for token in tokens if token in LAYOUT_TRANSITION_PROPS]
            if bad:
                failures.append(f"css_audit: {sel} transitions layout properties {bad}")
            if active and "all" in tokens:
                failures.append(f"css_audit: {sel} transitions all ({sample['transitionProperty']})")

    # `qq-pulse` must never animate box-shadow.
    for kf in checks["keyframes"]:
        if kf["name"] == "qq-pulse":
            for frame in kf["frames"]:
                if frame.get("boxShadow") or "box-shadow" in frame.get("css", ""):
                    failures.append("css_audit: @keyframes qq-pulse animates box-shadow")
        if kf["name"] == "qq-pulse-ring":
            for frame in kf["frames"]:
                if frame.get("boxShadow") or "box-shadow" in frame.get("css", ""):
                    failures.append("css_audit: @keyframes qq-pulse-ring animates box-shadow")
    if not any(kf["name"] == "qq-pulse-ring" for kf in checks["keyframes"]):
        checks["keyframe_note"] = "qq-pulse-ring not found"
    print(
        "ui_motion_audit: CSS checks -> "
        + ", ".join(f"{sel}={entry.get('total', 0)}" for sel, entry in checks["selectors"].items())
    )


# ---------------------------------------------------------------------------
# 2. Frame-time benchmarks
# ---------------------------------------------------------------------------


START_FRAME_PROBE_JS = """() => {
  window.__frameProbe = { deltas: [], active: true, last: 0 };
  const tick = (ts) => {
    const probe = window.__frameProbe;
    if (!probe || !probe.active) return;
    if (probe.last) probe.deltas.push(ts - probe.last);
    probe.last = ts;
    requestAnimationFrame(tick);
  };
  requestAnimationFrame(tick);
}"""


STOP_FRAME_PROBE_JS = """() => {
  const probe = window.__frameProbe;
  if (!probe) return { frames: 0, error: 'probe missing' };
  probe.active = false;
  const raw = probe.deltas.slice(1);
  window.__frameProbe = null;
  if (raw.length === 0) return { frames: 0, error: 'no frame deltas' };
  const sorted = [...raw].sort((a, b) => a - b);
  const at = (p) => sorted[Math.min(sorted.length - 1, Math.max(0, Math.ceil(sorted.length * p) - 1))];
  const sum = raw.reduce((a, b) => a + b, 0);
  const avg = sum / raw.length;
  return {
    frames: raw.length,
    p50: at(0.5),
    p95: at(0.95),
    max: sorted[sorted.length - 1],
    avg,
    fps: avg > 0 ? 1000 / avg : 0,
  };
}"""


def _seed_mock_tasks(page, count: int) -> None:
    page.wait_for_selector(".qq-task-card", timeout=8000)
    result = page.evaluate(SEED_TASKS_JS, count)
    if not result or not result.get("ok"):
        raise RuntimeError(f"failed to seed mock tasks: {result}")
    page.reload(wait_until="networkidle")
    page.wait_for_function(
        "(n) => document.querySelectorAll('.qq-task-card').length === n",
        arg=count,
        timeout=15000,
    )
    page.wait_for_timeout(350)


TOGGLE_FIRST_TODO_JS = """() => {
  const check = document.querySelector('.qq-task-card:not(.is-done) .qq-check');
  if (!check || check.disabled) return false;
  check.click();
  return true;
}"""

SET_SORT_JS = """(mode) => {
  const select = document.querySelector('.qq-sort select');
  if (!select) return false;
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set;
  setter.call(select, mode);
  select.dispatchEvent(new Event('change', { bubbles: true }));
  return true;
}"""


def _benchmark_a_run(page) -> dict:
    page.evaluate(SET_SORT_JS, "smart")
    page.wait_for_timeout(120)
    page.evaluate("() => window.scrollTo(0, 0)")
    page.wait_for_timeout(60)
    page.evaluate(START_FRAME_PROBE_JS)
    modes = ["smart", "deadline", "priority", "created"]
    toggles = 0
    sort_changes = 0
    for round_index in range(8):
        if page.evaluate(TOGGLE_FIRST_TODO_JS):
            toggles += 1
        page.wait_for_timeout(45)
        if page.evaluate(SET_SORT_JS, modes[(round_index + 1) % len(modes)]):
            sort_changes += 1
        page.wait_for_timeout(55)
    page.wait_for_timeout(220)
    stats = page.evaluate(STOP_FRAME_PROBE_JS)
    stats["toggles"] = toggles
    stats["sort_changes"] = sort_changes
    page.wait_for_timeout(140)
    return stats


def _benchmark_b_run(page) -> dict:
    page.evaluate("""() => {
      const list = document.querySelector('.qq-paper__list');
      if (list) list.scrollTop = 0;
    }""")
    page.wait_for_timeout(80)
    page.evaluate(START_FRAME_PROBE_JS)
    toggles = 0
    max_scroll = 0
    for round_index in range(6):
        page.evaluate(
            """(r) => {
              const list = document.querySelector('.qq-paper__list');
              if (!list) return 0;
              const max = Math.max(0, list.scrollHeight - list.clientHeight);
              const step = Math.max(240, Math.round(max * 0.18));
              const next = r % 2 === 0 ? Math.min(max, list.scrollTop + step) : Math.max(0, list.scrollTop - step);
              list.scrollTo({ top: next, behavior: 'smooth' });
              return max;
            }""",
            round_index,
        )
        page.wait_for_timeout(140)
        scroll_now = page.evaluate("() => { const l = document.querySelector('.qq-paper__list'); return l ? l.scrollTop : 0; }")
        max_scroll = max(max_scroll, scroll_now)
        clicked = page.evaluate(
            """() => {
              const checks = document.querySelectorAll('.qq-task-card:not(.is-done) .qq-check');
              if (!checks.length) return false;
              const list = document.querySelector('.qq-paper__list');
              const listRect = list ? list.getBoundingClientRect() : null;
              let target = checks[0];
              if (listRect) {
                for (const c of checks) {
                  const r = c.getBoundingClientRect();
                  if (r.top >= listRect.top && r.bottom <= listRect.bottom) { target = c; break; }
                }
              }
              if (target && !target.disabled) { target.click(); return true; }
              return false;
            }"""
        )
        if clicked:
            toggles += 1
        page.wait_for_timeout(60)
    page.wait_for_timeout(220)
    stats = page.evaluate(STOP_FRAME_PROBE_JS)
    stats["toggles"] = toggles
    stats["max_scroll"] = max_scroll
    page.wait_for_timeout(140)
    return stats


def _run_benchmark(browser, base_url: str, report: dict, failures: list[str], label: str, count: int, run_once) -> None:
    print(f"ui_motion_audit: benchmark {label} ({count} cards, warm-up + 3 runs)")
    ctx = browser.new_context(device_scale_factor=2)
    bench: dict = {"cards": count, "runs": [], "median_p95": None}
    report["benchmarks"][label] = bench
    try:
        page = _open_page(
            ctx,
            base_url,
            "#/main",
            1160,
            740,
            f"benchmark:{label}",
            report["console_errors"],
            report["page_errors"],
        )
        _seed_mock_tasks(page, count)

        warm = run_once(page)
        bench["warmup"] = warm
        print(
            f"ui_motion_audit: {label} warm-up -> frames={warm.get('frames', 0)} "
            f"P50={warm.get('p50', 0):.2f}ms P95={warm.get('p95', 0):.2f}ms max={warm.get('max', 0):.2f}ms "
            f"FPS={warm.get('fps', 0):.1f}"
        )
        for run_index in range(1, 4):
            stats = run_once(page)
            bench["runs"].append(stats)
            print(
                f"ui_motion_audit: {label} run {run_index} -> frames={stats.get('frames', 0)} "
                f"P50={stats.get('p50', 0):.2f}ms P95={stats.get('p95', 0):.2f}ms max={stats.get('max', 0):.2f}ms "
                f"FPS={stats.get('fps', 0):.1f}"
            )
            if not stats or stats.get("frames", 0) < 8:
                failures.append(f"benchmark {label} run {run_index}: insufficient frame samples ({stats})")
            if stats.get("toggles", 0) <= 0:
                failures.append(f"benchmark {label} run {run_index}: zero completion toggles executed")
            if "sort_changes" in stats and stats.get("sort_changes", 0) <= 0:
                failures.append(f"benchmark {label} run {run_index}: zero sort switches executed")
            if "max_scroll" in stats and stats.get("max_scroll", 0) <= 0:
                failures.append(f"benchmark {label} run {run_index}: list never scrolled")
        if bench["runs"]:
            p95s = [run["p95"] for run in bench["runs"] if run and "p95" in run]
            if len(p95s) == 3:
                median_p95 = statistics.median(p95s)
                bench["median_p95"] = round(median_p95, 3)
                print(
                    f"ui_motion_audit: {label} median P95 = {median_p95:.2f}ms "
                    f"(limit {P95_LIMIT_MS:.1f}ms)"
                )
                if median_p95 > P95_LIMIT_MS:
                    failures.append(f"benchmark {label}: median P95 {median_p95:.2f}ms > {P95_LIMIT_MS:.1f}ms")
            else:
                failures.append(f"benchmark {label}: expected 3 measured runs, got {len(p95s)}")
        page.close()
    finally:
        ctx.close()


# ---------------------------------------------------------------------------
# 3. Interruptibility & state continuity
# ---------------------------------------------------------------------------


def run_interruptibility(browser, base_url: str, report: dict, failures: list[str], pre_merge: bool) -> None:
    print("ui_motion_audit: [3/5] interruptibility & state continuity")
    result: dict = {}
    report["interruptibility"] = result
    ctx = browser.new_context(device_scale_factor=2)
    try:
        page = _open_page(
            ctx,
            base_url,
            "#/main",
            1160,
            740,
            "interruptibility",
            report["console_errors"],
            report["page_errors"],
            wait_selector=".qq-task-card",
        )
        page.wait_for_timeout(250)

        # (a) Rapid open -> close -> immediate reopen of CommandPalette.
        page.keyboard.press("Control+k")
        page.wait_for_selector(".qq-cmdk__dialog", state="visible", timeout=4000)
        page.keyboard.press("Escape")
        page.wait_for_timeout(25)
        page.keyboard.press("Control+k")
        page.wait_for_selector(".qq-cmdk__dialog", state="visible", timeout=4000)
        page.wait_for_timeout(300)
        dialog_count = page.locator(".qq-cmdk__dialog").count()
        dialog_visible = page.locator(".qq-cmdk__dialog").first.is_visible() if dialog_count else False
        input_locator = page.locator(".qq-cmdk__input").first
        input_locator.fill("同步")
        page.wait_for_timeout(80)
        input_value = input_locator.input_value() if input_locator.count() else ""
        item_count = page.locator(".qq-cmdk .qq-cmdk__item").count()
        result["command_palette_rapid_reopen"] = {
            "dialog_count": dialog_count,
            "dialog_visible": dialog_visible,
            "input_value": input_value,
            "item_count": item_count,
        }
        if dialog_count != 1 or not dialog_visible or input_value != "同步" or item_count < 1:
            failures.append(f"interruptibility: CommandPalette rapid reopen failed ({result['command_palette_rapid_reopen']})")
        page.keyboard.press("Escape")
        page.wait_for_selector(".qq-cmdk__dialog", state="hidden", timeout=4000)

        # (b) Settings tab sliding indicator.
        settings_btn = page.locator(".qq-toolbar__item[data-action='sync-settings']").first
        settings_btn.wait_for(state="visible", timeout=4000)
        settings_btn.click()
        page.wait_for_selector(".qq-settings", state="visible", timeout=5000)
        page.wait_for_timeout(350)
        if pre_merge:
            msg = "SKIP (pre-merge): SettingsTab .qq-slide-indicator transform (Worker #2)"
            print(f"ui_motion_audit: {msg}")
            result["settings_indicator"] = {"skipped": msg}
            report["skipped"].append(msg)
            page.locator("[data-settings-tab='ai']").first.click()
            page.wait_for_timeout(200)
            page.locator("[data-settings-tab='system']").first.click()
            page.wait_for_timeout(200)
        else:
            try:
                indicator = page.locator(".qq-settings__tabs .qq-slide-indicator").first
                indicator.wait_for(state="attached", timeout=4000)
                page.wait_for_timeout(200)
                t0 = indicator.evaluate("(el) => el.style.transform || ''")
                ready0 = indicator.get_attribute("data-ready")
                page.locator("[data-settings-tab='ai']").first.click()
                page.wait_for_timeout(380)
                t1 = indicator.evaluate("(el) => el.style.transform || ''")
                page.locator("[data-settings-tab='system']").first.click()
                page.wait_for_timeout(380)
                t2 = indicator.evaluate("(el) => el.style.transform || ''")
                result["settings_indicator"] = {"transforms": [t0, t1, t2], "ready": ready0}
                if not t0 or "translate3d" not in t0:
                    failures.append(f"interruptibility: SettingsTab indicator missing transform ({t0!r})")
                if t0 == t1 or t1 == t2:
                    failures.append(f"interruptibility: SettingsTab indicator transform did not change ({t0!r}, {t1!r}, {t2!r})")
                if ready0 == "false":
                    failures.append("interruptibility: SettingsTab indicator stayed data-ready=false")
            except Exception as exc:
                failures.append(f"interruptibility: SettingsTab .qq-slide-indicator check failed ({type(exc).__name__}: {exc})")
                result["settings_indicator"] = {"error": f"{type(exc).__name__}: {exc}"}

        # Back to task workspace.
        tasks_btn = page.locator(".qq-toolbar__item[data-action='tasks']").first
        tasks_btn.wait_for(state="visible", timeout=4000)
        tasks_btn.click()
        page.wait_for_selector(".qq-paper", state="visible", timeout=5000)
        page.wait_for_selector(".qq-task-card", state="visible", timeout=5000)
        page.wait_for_timeout(200)

        # (c) Bucket collapse / expand.
        bucket_btn = page.locator("button[title='按时间分桶查看']").first
        bucket_btn.wait_for(state="visible", timeout=4000)
        bucket_btn.click()
        page.wait_for_selector(".qq-bucket-head", state="visible", timeout=5000)
        head = page.locator(".qq-bucket-head").first
        expanded_before = head.get_attribute("aria-expanded")
        head.click()
        page.wait_for_timeout(280)
        collapsed = head.get_attribute("aria-expanded")
        head.click()
        page.wait_for_timeout(280)
        expanded_after = head.get_attribute("aria-expanded")
        result["bucket_toggle"] = {
            "before": expanded_before,
            "collapsed": collapsed,
            "after": expanded_after,
        }
        if expanded_before != "true" or collapsed != "false" or expanded_after != "true":
            failures.append(f"interruptibility: bucket aria-expanded failed ({result['bucket_toggle']})")
        bucket_btn.click()
        page.wait_for_timeout(260)

        # (d) Delete -> undo bar + timer -> Ctrl+Z restores.
        page.wait_for_selector(".qq-bucket-head", state="hidden", timeout=4000)
        page.wait_for_timeout(150)
        before_count = page.locator(".qq-task-card").count()
        delete_btn = page.locator(".qq-task-card__del").first
        delete_btn.wait_for(state="visible", timeout=4000)
        delete_btn.click()
        page.wait_for_selector(".qq-undo-bar", state="visible", timeout=5000)
        after_delete_count = page.locator(".qq-task-card").count()
        undo_state: dict = {
            "before": before_count,
            "after_delete": after_delete_count,
            "timer_animation": None,
        }
        if after_delete_count != before_count - 1:
            failures.append(
                f"interruptibility: delete count mismatch before={before_count} after={after_delete_count}"
            )
        if pre_merge:
            msg = "SKIP (pre-merge): .qq-undo-bar__timer render/animation (Worker #2)"
            print(f"ui_motion_audit: {msg}")
            undo_state["timer"] = {"skipped": msg}
            report["skipped"].append(msg)
        else:
            try:
                timer = page.locator(".qq-undo-bar__timer").first
                timer.wait_for(state="attached", timeout=4000)
                anim = timer.evaluate(
                    "(el) => { const cs = getComputedStyle(el); return { animationName: cs.animationName, transform: el.style.transform || cs.transform, duration: cs.animationDuration }; }"
                )
                undo_state["timer"] = anim
                if "qq-undo-countdown" not in (anim.get("animationName") or ""):
                    failures.append(f"interruptibility: .qq-undo-bar__timer animation missing ({anim})")
            except Exception as exc:
                failures.append(f"interruptibility: .qq-undo-bar__timer check failed ({type(exc).__name__}: {exc})")
                undo_state["timer"] = {"error": f"{type(exc).__name__}: {exc}"}
        page.keyboard.press("Control+z")
        page.wait_for_function(
            "(n) => document.querySelectorAll('.qq-task-card').length === n",
            arg=before_count,
            timeout=6000,
        )
        page.wait_for_selector(".qq-undo-bar", state="hidden", timeout=4000)
        undo_state["restored"] = page.locator(".qq-task-card").count()
        result["undo_restore"] = undo_state
        page.close()
    finally:
        ctx.close()


# ---------------------------------------------------------------------------
# 4. Reduced motion
# ---------------------------------------------------------------------------


def run_reduced_motion(browser, base_url: str, report: dict, failures: list[str]) -> None:
    print("ui_motion_audit: [4/5] reduced-motion audit")
    ctx = browser.new_context(device_scale_factor=2, reduced_motion="reduce")
    result: dict = {}
    report["reduced_motion"] = result
    try:
        page = _open_page(
            ctx,
            base_url,
            "#/main",
            1160,
            740,
            "reduced_motion",
            report["console_errors"],
            report["page_errors"],
            wait_selector=".qq-task-card",
        )
        page.wait_for_timeout(350)
        matches = page.evaluate("() => window.matchMedia('(prefers-reduced-motion: reduce)').matches")
        result["media_matches"] = matches
        result["dom"] = _audit_dom(page, "reduced_motion_1160")
        durations = page.evaluate(
            """() => {
              const read = (sel) => {
                const el = document.querySelector(sel);
                if (!el) return null;
                const cs = getComputedStyle(el);
                return { transitionDuration: cs.transitionDuration, animationDuration: cs.animationDuration };
              };
              return {
                collapsible: read('.qq-collapsible'),
                progressFill: read('.qq-progress__fill'),
                taskCard: read('.qq-task-card'),
              };
            }"""
        )
        result["durations"] = durations
        dom = result["dom"]
        if not matches:
            failures.append("reduced_motion: context did not report prefers-reduced-motion: reduce")
        if dom["docOverflow"] > 0 or dom["bodyOverflow"] > 0:
            failures.append(f"reduced_motion: overflow doc={dom['docOverflow']} body={dom['bodyOverflow']}")
        if dom["clippedButtons"]:
            failures.append(f"reduced_motion: clippedButtons={len(dom['clippedButtons'])}")
        if dom["offscreen"]:
            failures.append(f"reduced_motion: offscreen={len(dom['offscreen'])}")
        for key in ("collapsible", "progressFill"):
            entry = durations.get(key)
            if entry:
                values = _durations(entry.get("transitionDuration", "0s"))
                if max(values) > 0.08:
                    failures.append(f"reduced_motion: {key} transitionDuration too long ({entry.get('transitionDuration')})")
        print(
            f"ui_motion_audit: reduced-motion -> matches={matches} "
            f"overflow=({dom['docOverflow']},{dom['bodyOverflow']}) clipped={len(dom['clippedButtons'])} offscreen={len(dom['offscreen'])}"
        )
        page.close()
    finally:
        ctx.close()


# ---------------------------------------------------------------------------
# 5. Light + Dark x 6 viewport matrix
# ---------------------------------------------------------------------------


def run_matrix(browser, base_url: str, out_dir: Path, report: dict, failures: list[str]) -> None:
    print("ui_motion_audit: [5/5] light + dark x 6 viewports matrix")
    matrix: list[dict] = []
    report["matrix"] = matrix
    report["theme_guard"] = []
    for scheme in ("light", "dark"):
        ctx = browser.new_context(device_scale_factor=2, color_scheme=scheme)
        try:
            for name, width, height, route, kind in MATRIX_VIEWPORTS:
                label = f"{scheme}:{name}:{kind}"
                wait_selector = {"main": ".qq-task-card", "float": ".qq-fb-task", "pill": ".qq-pill"}[kind]
                try:
                    page = _open_page(
                        ctx,
                        base_url,
                        route,
                        width,
                        height,
                        f"matrix:{label}",
                        report["console_errors"],
                        report["page_errors"],
                        wait_selector=wait_selector,
                    )
                    page.wait_for_timeout(320)
                    dom = _audit_dom(page, label)
                    entry: dict = {"scheme": scheme, "name": name, "kind": kind, "dom": dom}
                    dark_matches = page.evaluate("() => window.matchMedia('(prefers-color-scheme: dark)').matches")
                    entry["dark_matches"] = dark_matches
                    if scheme == "dark" and not dark_matches:
                        failures.append(f"matrix {label}: color_scheme=dark not applied")
                    if scheme == "light" and dark_matches:
                        failures.append(f"matrix {label}: color_scheme=light leaked dark media query")
                    bg_note = ""
                    if kind == "main":
                        surfaces = page.evaluate(SURFACE_BG_JS, [".qq-paper", ".qq-app"])
                        chosen = next((s for s in surfaces if s.get("found") and s.get("source")), None)
                        report["theme_guard"].append({"label": label, "surfaces": surfaces, "chosen": chosen})
                        if chosen is None or chosen.get("avg") is None:
                            failures.append(f"matrix {label}: unable to compute surface background luminance")
                        else:
                            bg_note = f" bg_avg={chosen['avg']}"
                            if scheme == "dark" and float(chosen["avg"]) >= DARK_LUMINANCE_MAX:
                                failures.append(
                                    f"matrix {label}: dark surface {chosen['selector']} avg RGB {chosen['avg']} >= {DARK_LUMINANCE_MAX}"
                                )
                            elif scheme == "light" and float(chosen["avg"]) <= DARK_LUMINANCE_MAX:
                                failures.append(
                                    f"matrix {label}: light surface {chosen['selector']} avg RGB {chosen['avg']} unexpectedly dark"
                                )

                    if dom["docOverflow"] > 0 or dom["bodyOverflow"] > 0:
                        failures.append(
                            f"matrix {label}: overflow doc={dom['docOverflow']} body={dom['bodyOverflow']}"
                        )
                    if dom["clippedButtons"]:
                        failures.append(f"matrix {label}: clippedButtons={len(dom['clippedButtons'])} {dom['clippedButtons'][:2]}")
                    if dom["offscreen"]:
                        failures.append(f"matrix {label}: offscreen={len(dom['offscreen'])} {dom['offscreen'][:2]}")

                    key = (scheme, name)
                    if key in KEY_PNGS:
                        shot_path = out_dir / KEY_PNGS[key]
                        page.screenshot(path=str(shot_path))
                        entry["screenshot"] = shot_path.name

                    transparency = page.evaluate(TRANSPARENCY_AUDIT_JS, {"scheme": scheme, "kind": kind})
                    entry["transparency"] = transparency
                    preview = transparency["preview"]
                    if not preview["hasPreviewClass"]:
                        failures.append(f"matrix {label}: preview phase missing .is-browser-preview on html")
                    if preview["windowAttr"] != kind:
                        failures.append(
                            f"matrix {label}: preview phase data-window={preview['windowAttr']!r}, expected {kind!r}"
                        )
                    if preview["effectiveScheme"] != scheme:
                        failures.append(
                            f"matrix {label}: preview phase data-effective-scheme={preview['effectiveScheme']!r}, "
                            f"expected {scheme!r}"
                        )
                    preview_bg = preview["bodyBackgroundImage"]
                    if not preview["isRadialGradient"]:
                        failures.append(
                            f"matrix {label}: preview body backgroundImage is not radial-gradient ({preview_bg[:120]!r})"
                        )
                    if not preview["matchedExpectedStop"]:
                        failures.append(
                            f"matrix {label}: preview body backgroundImage missing expected {scheme}/{kind} stop "
                            f"{preview['expectedStop']!r} ({preview_bg[:160]!r})"
                        )
                    avg_stop = preview["avgStopLuminance"]
                    if avg_stop is None:
                        failures.append(
                            f"matrix {label}: preview body backgroundImage has no parseable RGB stops "
                            f"({preview_bg[:160]!r})"
                        )
                    elif scheme == "dark" and float(avg_stop) >= DARK_LUMINANCE_MAX:
                        failures.append(
                            f"matrix {label}: dark preview body backdrop too bright "
                            f"(avg stop RGB {avg_stop} >= {DARK_LUMINANCE_MAX})"
                        )
                    elif scheme == "light" and float(avg_stop) <= DARK_LUMINANCE_MAX:
                        failures.append(
                            f"matrix {label}: light preview body backdrop too dark "
                            f"(avg stop RGB {avg_stop} <= {DARK_LUMINANCE_MAX})"
                        )
                    for node in transparency["nonPreviewNodes"]:
                        selector = node["selector"]
                        if not node["found"]:
                            failures.append(f"matrix {label}: non-preview transparency node missing {selector}")
                            continue
                        if node["backgroundColor"] != "rgba(0, 0, 0, 0)" or node["backgroundImage"] != "none":
                            failures.append(
                                f"matrix {label}: non-preview transparency regression on {selector}: "
                                f"backgroundColor={node['backgroundColor']!r} backgroundImage={node['backgroundImage']!r}"
                            )

                    matrix.append(entry)
                    print(
                        f"ui_motion_audit: matrix {label} -> overflow=({dom['docOverflow']},{dom['bodyOverflow']}) "
                        f"clipped={len(dom['clippedButtons'])} offscreen={len(dom['offscreen'])}{bg_note}"
                    )
                    page.close()
                except Exception as exc:  # keep auditing remaining cells
                    failures.append(f"matrix {label}: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: matrix {label} FAILED: {exc}")
        finally:
            ctx.close()


# ---------------------------------------------------------------------------
# 6. Settings → System AI MCP setup card (light + dark x 3 viewports)
# ---------------------------------------------------------------------------

SETTINGS_MCP_VIEWPORTS = [
    ("1160x740", 1160, 740),
    ("980x640", 980, 640),
    ("390x844", 390, 844),
]

LONG_MCP_PATH = (
    "/Applications/WeChime.app/Contents/MacOS/very-long-bundled-sidecar-directory-name/"
    "wx-todo-mcp-extra-long-binary-name-for-truncation-audit"
)

MCP_CARD_LAYOUT_JS = """(payload) => {
  const { path } = payload;
  const card = document.querySelector('[data-testid="mcp-setup-card"]');
  if (!card) return { found: false };
  const pathEl = card.querySelector('.qq-mcp-path');
  if (!pathEl) return { found: true, pathFound: false };
  pathEl.textContent = path;
  pathEl.setAttribute('title', path);
  const cardRect = card.getBoundingClientRect();
  const pathRect = pathEl.getBoundingClientRect();
  const cs = getComputedStyle(pathEl);
  const scroll = document.querySelector('.qq-settings__scroll');
  const details = card.querySelector('.qq-mcp-details');
  const preview = card.querySelector('.qq-mcp-preview');
  const buttons = Array.from(card.querySelectorAll('.qq-mcp-actions button')).map((btn) => {
    const r = btn.getBoundingClientRect();
    const bcs = getComputedStyle(btn);
    return {
      text: (btn.innerText || '').trim(),
      left: Math.round(r.left),
      right: Math.round(r.right),
      width: Math.round(r.width),
      clipped: btn.scrollWidth > btn.clientWidth + 2 && bcs.overflowX !== 'visible',
    };
  });
  return {
    found: true,
    pathFound: true,
    pathText: pathEl.textContent || '',
    cardLeft: Math.round(cardRect.left),
    cardRight: Math.round(cardRect.right),
    cardWidth: Math.round(cardRect.width),
    pathLeft: Math.round(pathRect.left),
    pathRight: Math.round(pathRect.right),
    pathClientWidth: pathEl.clientWidth,
    pathScrollWidth: pathEl.scrollWidth,
    pathTruncated: pathEl.scrollWidth > pathEl.clientWidth + 1,
    pathWhiteSpace: cs.whiteSpace,
    pathOverflowX: cs.overflowX,
    pathTextOverflow: cs.textOverflow,
    detailsOpen: Boolean(details && details.open),
    previewFound: Boolean(preview),
    previewScrollWidth: preview ? preview.scrollWidth : 0,
    previewClientWidth: preview ? preview.clientWidth : 0,
    previewBackground: preview ? getComputedStyle(preview).backgroundColor : '',
    buttons,
    docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    bodyOverflow: document.body.scrollWidth - document.body.clientWidth,
    settingsOverflow: scroll ? scroll.scrollWidth - scroll.clientWidth : 0,
    viewport: { w: window.innerWidth, h: window.innerHeight },
    effectiveScheme: document.documentElement.getAttribute('data-effective-scheme') || '',
  };
}"""


def _rgb_avg(css_color: str) -> float | None:
    match = re.search(r"rgba?\((\d+),\s*(\d+),\s*(\d+)", css_color or "")
    if not match:
        return None
    return (int(match.group(1)) + int(match.group(2)) + int(match.group(3))) / 3.0


def _check_settings_mcp_layout(layout: dict, label: str, scheme: str, failures: list[str]) -> None:
    if not layout.get("found"):
        failures.append(f"{label}: MCP setup card missing")
        return
    if not layout.get("pathFound"):
        failures.append(f"{label}: MCP program path element missing")
        return
    if layout.get("effectiveScheme") != scheme:
        failures.append(f"{label}: effective scheme {layout.get('effectiveScheme')!r} != {scheme!r}")
    if layout["docOverflow"] > 0 or layout["bodyOverflow"] > 0:
        failures.append(f"{label}: overflow doc={layout['docOverflow']} body={layout['bodyOverflow']}")
    if layout["settingsOverflow"] > 1:
        failures.append(f"{label}: settings scroll overflow={layout['settingsOverflow']}")
    if layout["cardLeft"] < -2 or layout["cardRight"] > layout["viewport"]["w"] + 2:
        failures.append(
            f"{label}: card outside viewport ({layout['cardLeft']}..{layout['cardRight']} in {layout['viewport']['w']})"
        )
    if not layout["pathTruncated"]:
        failures.append(
            f"{label}: long MCP path was not truncated "
            f"(scroll={layout['pathScrollWidth']} client={layout['pathClientWidth']})"
        )
    if layout["pathWhiteSpace"] != "nowrap":
        failures.append(f"{label}: path white-space={layout['pathWhiteSpace']!r}")
    if layout["pathOverflowX"] != "hidden":
        failures.append(f"{label}: path overflow-x={layout['pathOverflowX']!r}")
    if layout["pathTextOverflow"] != "ellipsis":
        failures.append(f"{label}: path text-overflow={layout['pathTextOverflow']!r}")
    if layout["pathRight"] > layout["cardRight"] + 2:
        failures.append(f"{label}: path overflows card ({layout['pathRight']} > {layout['cardRight']})")
    buttons = layout.get("buttons") or []
    if len(buttons) != 2:
        failures.append(f"{label}: expected 2 MCP actions, got {len(buttons)}")
    for button in buttons:
        if button["clipped"]:
            failures.append(f"{label}: clipped MCP button {button['text']!r}")
        if button["left"] < layout["cardLeft"] - 2 or button["right"] > layout["cardRight"] + 2:
            failures.append(f"{label}: MCP button {button['text']!r} outside card")
        if button["right"] > layout["viewport"]["w"] + 2:
            failures.append(f"{label}: MCP button {button['text']!r} offscreen")


def run_settings_mcp_audit(browser, base_url: str, report: dict, failures: list[str]) -> None:
    print("ui_motion_audit: [6/6] settings AI MCP card light/dark viewport audit")
    results: list[dict] = []
    report["mcp_settings"] = results
    for scheme in ("light", "dark"):
        ctx = browser.new_context(device_scale_factor=2, color_scheme=scheme)
        try:
            for name, width, height in SETTINGS_MCP_VIEWPORTS:
                label = f"mcp-settings:{scheme}:{name}"
                try:
                    page = _open_page(
                        ctx,
                        base_url,
                        "#/main",
                        width,
                        height,
                        label,
                        report["console_errors"],
                        report["page_errors"],
                        wait_selector=".qq-task-card",
                    )
                    page.wait_for_timeout(220)
                    settings_btn = page.locator(".qq-toolbar__item[data-action='sync-settings']").first
                    settings_btn.wait_for(state="visible", timeout=4000)
                    settings_btn.click()
                    page.wait_for_selector(".qq-settings", state="visible", timeout=5000)
                    page.locator("[data-settings-tab='system']").first.click()
                    page.wait_for_selector('[data-testid="mcp-setup-card"]', state="visible", timeout=4000)
                    page.wait_for_timeout(220)

                    collapsed_layout = page.evaluate(MCP_CARD_LAYOUT_JS, {"path": LONG_MCP_PATH})
                    if collapsed_layout.get("detailsOpen"):
                        failures.append(f"{label}: MCP prompt details should start collapsed")
                    _check_settings_mcp_layout(collapsed_layout, f"{label}:collapsed", scheme, failures)
                    collapsed_dom = _audit_dom(page, f"{label}:collapsed")
                    if collapsed_dom["docOverflow"] > 0 or collapsed_dom["bodyOverflow"] > 0:
                        failures.append(
                            f"{label}:collapsed: overflow doc={collapsed_dom['docOverflow']} "
                            f"body={collapsed_dom['bodyOverflow']}"
                        )
                    if collapsed_dom["clippedButtons"]:
                        failures.append(f"{label}:collapsed: clippedButtons={len(collapsed_dom['clippedButtons'])}")
                    if collapsed_dom["offscreen"]:
                        failures.append(f"{label}:collapsed: offscreen={len(collapsed_dom['offscreen'])}")

                    page.locator('[data-testid="mcp-setup-card"] .qq-mcp-details summary').first.click()
                    page.wait_for_timeout(180)
                    expanded_layout = page.evaluate(MCP_CARD_LAYOUT_JS, {"path": LONG_MCP_PATH})
                    if not expanded_layout.get("detailsOpen"):
                        failures.append(f"{label}: MCP prompt details did not expand")
                    if not expanded_layout.get("previewFound"):
                        failures.append(f"{label}: MCP prompt preview missing when expanded")
                    elif expanded_layout["previewScrollWidth"] > expanded_layout["previewClientWidth"] + 1:
                        failures.append(
                            f"{label}: MCP preview horizontal overflow "
                            f"({expanded_layout['previewScrollWidth']} > {expanded_layout['previewClientWidth']})"
                        )
                    preview_avg = _rgb_avg(expanded_layout.get("previewBackground", ""))
                    if preview_avg is None:
                        failures.append(
                            f"{label}: unable to parse preview background {expanded_layout.get('previewBackground')!r}"
                        )
                    elif scheme == "dark" and preview_avg >= DARK_LUMINANCE_MAX:
                        failures.append(f"{label}: dark preview background too bright (avg {preview_avg:.1f})")
                    elif scheme == "light" and preview_avg <= DARK_LUMINANCE_MAX:
                        failures.append(f"{label}: light preview background unexpectedly dark (avg {preview_avg:.1f})")
                    _check_settings_mcp_layout(expanded_layout, f"{label}:expanded", scheme, failures)
                    expanded_dom = _audit_dom(page, f"{label}:expanded")
                    if expanded_dom["docOverflow"] > 0 or expanded_dom["bodyOverflow"] > 0:
                        failures.append(
                            f"{label}:expanded: overflow doc={expanded_dom['docOverflow']} "
                            f"body={expanded_dom['bodyOverflow']}"
                        )
                    if expanded_dom["clippedButtons"]:
                        failures.append(f"{label}:expanded: clippedButtons={len(expanded_dom['clippedButtons'])}")
                    if expanded_dom["offscreen"]:
                        failures.append(f"{label}:expanded: offscreen={len(expanded_dom['offscreen'])}")

                    results.append(
                        {
                            "label": label,
                            "scheme": scheme,
                            "viewport": name,
                            "collapsed": {
                                "truncated": collapsed_layout.get("pathTruncated"),
                                "pathClientWidth": collapsed_layout.get("pathClientWidth"),
                                "pathScrollWidth": collapsed_layout.get("pathScrollWidth"),
                                "docOverflow": collapsed_layout.get("docOverflow"),
                                "bodyOverflow": collapsed_layout.get("bodyOverflow"),
                            },
                            "expanded": {
                                "previewBackground": expanded_layout.get("previewBackground"),
                                "previewAvg": preview_avg,
                                "previewScrollWidth": expanded_layout.get("previewScrollWidth"),
                                "previewClientWidth": expanded_layout.get("previewClientWidth"),
                                "docOverflow": expanded_layout.get("docOverflow"),
                                "bodyOverflow": expanded_layout.get("bodyOverflow"),
                            },
                        }
                    )
                    print(
                        f"ui_motion_audit: {label} -> truncated={collapsed_layout.get('pathTruncated')} "
                        f"docOverflow=({collapsed_layout.get('docOverflow')},{expanded_layout.get('docOverflow')}) "
                        f"preview={expanded_layout.get('previewScrollWidth')}/{expanded_layout.get('previewClientWidth')}"
                    )
                    page.close()
                except Exception as exc:
                    failures.append(f"{label}: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: {label} FAILED: {exc}")
        finally:
            ctx.close()



# ---------------------------------------------------------------------------
# 7. v2.0 dismiss feedback dialog / manager / UndoBar audit
# ---------------------------------------------------------------------------

FEEDBACK_VIEWPORTS = [
    ("1160x740", 1160, 740),
    ("980x640", 980, 640),
    ("390x844", 390, 844),
]

LONG_FEEDBACK_TITLE = "超长标题审计：" + "跨部门协同项目进度同步与验收材料准备及后续跟进事项安排" * 5
LONG_FEEDBACK_CHAT = "超长群名审计：" + "匿名测试群聊名称重复排列" * 8
LONG_FEEDBACK_SNIPPET = "超长聊天片段审计：" + "这是一条用于验证匿名聊天片段自动换行的匿名测试内容。" * 6
LONG_FEEDBACK_REASON = "超长原因审计：" + "这里的理由只用于验证自动换行和按钮不溢出。" * 60
FEEDBACK_REASON_160 = ("审计原因报价和合同由销售负责😀无需我跟进纯背景通知" * 12)[:160]
FEEDBACK_KEYWORD_64 = ("审计关键词😀" * 12)[:64]


DISMISS_LAYOUT_JS = r"""() => {
  const rect = (el) => {
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return {
      left: Math.round(r.left * 100) / 100,
      right: Math.round(r.right * 100) / 100,
      top: Math.round(r.top * 100) / 100,
      bottom: Math.round(r.bottom * 100) / 100,
      width: Math.round(r.width * 100) / 100,
      height: Math.round(r.height * 100) / 100,
    };
  };
  const modal = document.querySelector('.qq-dismiss-modal');
  if (!modal) return { found: false };
  const body = modal.querySelector('.qq-dismiss-modal__body');
  const header = modal.querySelector('.qq-dialog__titlebar');
  const footer = modal.querySelector('.qq-dialog__foot');
  const title = modal.querySelector('.qq-dismiss-task__title');
  const meta = modal.querySelector('.qq-dismiss-task__meta');
  const metaSpan = meta ? meta.querySelector('span') : null;
  const snippetText = modal.querySelector('.qq-dismiss-snippet__text');
  const chips = Array.from(modal.querySelectorAll('.qq-dismiss-chip'));
  const folds = Array.from(modal.querySelectorAll('.qq-dismiss-fold')).map((fold) => {
    const trigger = fold.querySelector('.qq-dismiss-fold__trigger');
    const panel = fold.querySelector('.qq-dismiss-fold__panel');
    const pcs = panel ? getComputedStyle(panel) : null;
    return {
      triggerText: trigger ? (trigger.textContent || '').trim() : '',
      expanded: trigger ? trigger.getAttribute('aria-expanded') : null,
      trigger: rect(trigger),
      panel: rect(panel),
      panelScrollWidth: panel ? panel.scrollWidth : 0,
      panelClientWidth: panel ? panel.clientWidth : 0,
      panelOverflowX: pcs ? pcs.overflowX : '',
    };
  });
  const controls = Array.from(modal.querySelectorAll('button, input, textarea'))
    .filter((el) => {
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      return r.width > 0 && r.height > 0 && cs.display !== 'none' && cs.visibility !== 'hidden';
    })
    .map((el) => {
      const cs = getComputedStyle(el);
      return {
        tag: el.tagName,
        text: (el.innerText || el.getAttribute('aria-label') || el.getAttribute('placeholder') || '').trim().slice(0, 40),
        ariaLabel: el.getAttribute('aria-label') || '',
        rect: rect(el),
        clipped: el.tagName === 'BUTTON' && el.scrollWidth > el.clientWidth + 2 && cs.overflowX !== 'visible',
        disabled: el.disabled === true,
      };
    });
  const scrollInfo = { scrollHeight: 0, clientHeight: 0, scrollWidth: 0, clientWidth: 0, overflowY: '', overflowX: '', scrollTopMoved: 0, scrollStable: true };
  if (body) {
    const cs = getComputedStyle(body);
    scrollInfo.scrollHeight = body.scrollHeight;
    scrollInfo.clientHeight = body.clientHeight;
    scrollInfo.scrollWidth = body.scrollWidth;
    scrollInfo.clientWidth = body.clientWidth;
    scrollInfo.overflowY = cs.overflowY;
    scrollInfo.overflowX = cs.overflowX;
    const hTop = header ? header.getBoundingClientRect().top : 0;
    const fTop = footer ? footer.getBoundingClientRect().top : 0;
    body.scrollTop = body.scrollHeight;
    scrollInfo.scrollTopMoved = body.scrollTop;
    const hAfter = header ? header.getBoundingClientRect().top : 0;
    const fAfter = footer ? footer.getBoundingClientRect().top : 0;
    scrollInfo.scrollStable = Math.abs(hAfter - hTop) < 0.75 && Math.abs(fAfter - fTop) < 0.75;
    body.scrollTop = 0;
  }
  const wrap = (el) => el ? {
    rect: rect(el),
    scrollWidth: el.scrollWidth,
    clientWidth: el.clientWidth,
    scrollHeight: el.scrollHeight,
    clientHeight: el.clientHeight,
    text: (el.textContent || '').slice(0, 80),
  } : null;
  return {
    found: true,
    viewport: { w: window.innerWidth, h: window.innerHeight },
    docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    bodyOverflow: document.body.scrollWidth - document.body.clientWidth,
    modal: rect(modal),
    modalScrollWidth: modal.scrollWidth,
    modalClientWidth: modal.clientWidth,
    header: rect(header),
    footer: rect(footer),
    body: rect(body),
    scroll: scrollInfo,
    title: wrap(title),
    meta: wrap(meta),
    metaSpan: wrap(metaSpan),
    snippet: wrap(snippetText),
    chips: chips.map((chip) => ({
      text: (chip.textContent || '').trim(),
      rect: rect(chip),
      clipped: chip.scrollWidth > chip.clientWidth + 2 && getComputedStyle(chip).overflowX !== 'visible',
    })),
    folds,
    controls,
    activeId: document.activeElement ? document.activeElement.id : '',
  };
}"""


MANAGER_LAYOUT_JS = r"""() => {
  const rect = (el) => {
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return {
      left: Math.round(r.left * 100) / 100,
      right: Math.round(r.right * 100) / 100,
      top: Math.round(r.top * 100) / 100,
      bottom: Math.round(r.bottom * 100) / 100,
      width: Math.round(r.width * 100) / 100,
      height: Math.round(r.height * 100) / 100,
    };
  };
  const modal = document.querySelector('.qq-feedback-manager');
  if (!modal) return { found: false };
  const body = modal.querySelector('.qq-feedback-manager__body');
  const bar = modal.querySelector('.qq-feedback-manager__bar');
  const header = modal.querySelector('.qq-dialog__titlebar');
  const footer = modal.querySelector('.qq-feedback-manager__foot');
  const row = modal.querySelector('.qq-feedback-row');
  const main = row ? row.querySelector('.qq-feedback-row__main') : null;
  const actions = row ? row.querySelector('.qq-feedback-row__actions') : null;
  const title = row ? row.querySelector('.qq-feedback-row__title') : null;
  const group = row ? row.querySelector('.qq-feedback-row__group') : null;
  const reason = row ? row.querySelector('.qq-feedback-row__reason') : null;
  const search = modal.querySelector('.qq-feedback-search');
  const groupFilter = modal.querySelector('.qq-feedback-group-filter');
  const controls = Array.from(modal.querySelectorAll('button, input, textarea, select'))
    .filter((el) => {
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      return r.width > 0 && r.height > 0 && cs.display !== 'none' && cs.visibility !== 'hidden';
    })
    .map((el) => {
      const cs = getComputedStyle(el);
      return {
        tag: el.tagName,
        text: (el.innerText || el.getAttribute('aria-label') || el.getAttribute('placeholder') || '').trim().slice(0, 40),
        rect: rect(el),
        clipped: el.tagName === 'BUTTON' && el.scrollWidth > el.clientWidth + 2 && cs.overflowX !== 'visible',
        disabled: el.disabled === true,
      };
    });
  const ancestors = [];
  let cur = modal.parentElement;
  while (cur && cur !== document.documentElement) {
    const cs = getComputedStyle(cur);
    ancestors.push({
      tag: cur.tagName,
      cls: typeof cur.className === 'string' ? cur.className : '',
      overflow: cs.overflow,
      overflowX: cs.overflowX,
      overflowY: cs.overflowY,
      transform: cs.transform,
      contain: cs.contain,
      clipPath: cs.clipPath,
      filter: cs.filter,
      perspective: cs.perspective,
      rect: rect(cur),
    });
    cur = cur.parentElement;
  }
  const scrollInfo = { scrollHeight: 0, clientHeight: 0, scrollWidth: 0, clientWidth: 0, overflowY: '', overflowX: '', scrollTopMoved: 0, scrollStable: true };
  if (body) {
    const cs = getComputedStyle(body);
    scrollInfo.scrollHeight = body.scrollHeight;
    scrollInfo.clientHeight = body.clientHeight;
    scrollInfo.scrollWidth = body.scrollWidth;
    scrollInfo.clientWidth = body.clientWidth;
    scrollInfo.overflowY = cs.overflowY;
    scrollInfo.overflowX = cs.overflowX;
    const hTop = header ? header.getBoundingClientRect().top : 0;
    const fTop = footer ? footer.getBoundingClientRect().top : 0;
    body.scrollTop = body.scrollHeight;
    scrollInfo.scrollTopMoved = body.scrollTop;
    const hAfter = header ? header.getBoundingClientRect().top : 0;
    const fAfter = footer ? footer.getBoundingClientRect().top : 0;
    scrollInfo.scrollStable = Math.abs(hAfter - hTop) < 0.75 && Math.abs(fAfter - fTop) < 0.75;
    body.scrollTop = 0;
  }
  const wrap = (el) => el ? {
    rect: rect(el),
    scrollWidth: el.scrollWidth,
    clientWidth: el.clientWidth,
    scrollHeight: el.scrollHeight,
    clientHeight: el.clientHeight,
    text: (el.textContent || '').slice(0, 80),
  } : null;
  const buttons = controls.filter((c) => c.tag === 'BUTTON').map((c) => c.text);
  return {
    found: true,
    viewport: { w: window.innerWidth, h: window.innerHeight },
    docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    bodyOverflow: document.body.scrollWidth - document.body.clientWidth,
    modal: rect(modal),
    header: rect(header),
    footer: rect(footer),
    bar: rect(bar),
    body: rect(body),
    scroll: scrollInfo,
    search: rect(search),
    groupFilter: rect(groupFilter),
    row: wrap(row),
    main: wrap(main),
    actions: wrap(actions),
    title: wrap(title),
    group: wrap(group),
    reason: wrap(reason),
    controls,
    buttons,
    ancestors,
    insideSettings: Boolean(modal.closest('.qq-settings, .qq-settings__scroll')),
    settingsAncestor: Boolean(modal.closest('.qq-settings, .qq-settings__scroll')),
  };
}"""


BUTTON_CONTRAST_JS = r"""(selector) => {
  const root = document.querySelector(selector);
  if (!root) return { found: false, buttons: [] };
  const parseColors = (text) => {
    const out = [];
    const re = /rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)(?:\s*,\s*([\d.]+))?\s*\)/g;
    let m;
    while ((m = re.exec(text || ''))) {
      out.push([Number(m[1]), Number(m[2]), Number(m[3]), m[4] === undefined ? 1 : Number(m[4])]);
    }
    return out;
  };
  const effectiveBackgrounds = (el) => {
    let cur = el;
    while (cur && cur.nodeType === 1) {
      const cs = getComputedStyle(cur);
      const gradient = parseColors(cs.backgroundImage).filter((c) => c[3] > 0.1);
      if (gradient.length) return gradient.map((c) => [c[0], c[1], c[2]]);
      const solid = parseColors(cs.backgroundColor).filter((c) => c[3] > 0.5);
      if (solid.length) return [[solid[0][0], solid[0][1], solid[0][2]]];
      cur = cur.parentElement;
    }
    return [[255, 255, 255]];
  };
  const buttons = Array.from(root.querySelectorAll('button'))
    .filter((btn) => {
      const r = btn.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0 || btn.disabled) return false;
      const cs = getComputedStyle(btn);
      return cs.display !== 'none' && cs.visibility !== 'hidden';
    })
    .map((btn) => {
      const text = (btn.innerText || '').trim();
      if (!text) return null;
      const cs = getComputedStyle(btn);
      const fg = parseColors(cs.color)[0] || [0, 0, 0, 1];
      return {
        text: text.slice(0, 30),
        cls: typeof btn.className === 'string' ? btn.className : '',
        fg: [fg[0], fg[1], fg[2]],
        bgs: effectiveBackgrounds(btn),
        fontSize: parseFloat(cs.fontSize) || 12,
        fontWeight: parseInt(cs.fontWeight, 10) || 400,
      };
    })
    .filter(Boolean);
  return { found: true, buttons };
}"""


UNDO_BAR_JS = r"""() => {
  const bar = document.querySelector('.qq-undo-bar');
  if (!bar) return { found: false };
  const timer = bar.querySelector('.qq-undo-bar__timer');
  const btn = bar.querySelector('.qq-undo-bar__btn');
  const close = bar.querySelector('.qq-undo-bar__close');
  const label = bar.querySelector('.qq-undo-bar__label');
  const r = bar.getBoundingClientRect();
  const tr = timer ? timer.getBoundingClientRect() : null;
  const cs = timer ? getComputedStyle(timer) : null;
  const parseSec = (s) => {
    const text = (s || '').trim();
    if (text.endsWith('ms')) return parseFloat(text) / 1000;
    if (text.endsWith('s')) return parseFloat(text);
    return parseFloat(text) || 0;
  };
  const parseMs = (s) => {
    const text = (s || '').trim();
    if (text.endsWith('ms')) return parseFloat(text);
    if (text.endsWith('s')) return parseFloat(text) * 1000;
    return parseFloat(text) || 0;
  };
  return {
    found: true,
    viewport: { w: window.innerWidth, h: window.innerHeight },
    rect: { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height },
    label: label ? (label.textContent || '').trim() : '',
    buttonText: btn ? (btn.textContent || '').trim() : '',
    opId: bar.getAttribute('data-op-id') || '',
    conflict: bar.getAttribute('data-conflict') || '',
    timer: timer ? {
      animationName: cs.animationName,
      computedDurationMs: parseSec(cs.animationDuration) * 1000,
      computedDelayMs: parseSec(cs.animationDelay) * 1000,
      inlineDurationMs: parseMs(timer.style.animationDuration),
      inlineDelayMs: parseMs(timer.style.animationDelay),
      rect: { left: tr.left, right: tr.right, top: tr.top, bottom: tr.bottom, width: tr.width, height: tr.height },
      transform: cs.transform,
    } : null,
    closeRect: close ? (() => { const c = close.getBoundingClientRect(); return { left: c.left, right: c.right, top: c.top, bottom: c.bottom }; })() : null,
    toastCount: document.querySelectorAll('.qq-toast').length,
    toastTexts: Array.from(document.querySelectorAll('.qq-toast')).map((el) => (el.textContent || '').trim()),
  };
}"""


def _parse_duration_ms(value: str) -> float | None:
    text = (value or "").strip().lower()
    if not text:
        return None
    try:
        if text.endswith("ms"):
            return float(text[:-2])
        if text.endswith("s"):
            return float(text[:-1]) * 1000.0
        return float(text) * 1000.0
    except ValueError:
        return None


def _srgb_channel(value: float) -> float:
    c = value / 255.0
    return c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4


def _contrast_ratio(fg: list[int], bg: list[int]) -> float:
    l1 = 0.2126 * _srgb_channel(fg[0]) + 0.7152 * _srgb_channel(fg[1]) + 0.0722 * _srgb_channel(fg[2])
    l2 = 0.2126 * _srgb_channel(bg[0]) + 0.7152 * _srgb_channel(bg[1]) + 0.0722 * _srgb_channel(bg[2])
    hi, lo = max(l1, l2), min(l1, l2)
    return (hi + 0.05) / (lo + 0.05)


def _check_feedback_button_contrast(
    page,
    selector: str,
    label: str,
    scheme: str,
    failures: list[str],
) -> list[dict]:
    data = page.evaluate(BUTTON_CONTRAST_JS, selector)
    if not data.get("found"):
        failures.append(f"{label}: contrast root {selector} missing")
        return []
    rows: list[dict] = []
    for button in data.get("buttons") or []:
        fg = button.get("fg") or [0, 0, 0]
        bgs = button.get("bgs") or [[255, 255, 255]]
        ratio = min(_contrast_ratio(fg, bg) for bg in bgs)
        font_size = float(button.get("fontSize") or 12)
        weight = int(button.get("fontWeight") or 400)
        large = font_size >= 18 or (font_size >= 14 and weight >= 700)
        required = 3.0 if large else 4.5
        passed = ratio + 0.02 >= required
        entry = {
            "text": button.get("text"),
            "cls": button.get("cls"),
            "ratio": round(ratio, 2),
            "required": required,
            "passed": passed,
        }
        rows.append(entry)
        if scheme == "dark" and not passed:
            failures.append(
                f"{label}: dark button contrast too low for {entry['text']!r} "
                f"({ratio:.2f} < {required}, cls={entry['cls']})"
            )
    if not rows:
        failures.append(f"{label}: no visible text buttons for contrast check")
    return rows


def _inside_rect(inner: dict, outer: dict, tolerance: float = 2.0) -> bool:
    return (
        inner["left"] >= outer["left"] - tolerance
        and inner["right"] <= outer["right"] + tolerance
        and inner["top"] >= outer["top"] - tolerance
        and inner["bottom"] <= outer["bottom"] + tolerance
    )


def _check_dismiss_layout(layout: dict, label: str, scheme: str, failures: list[str], contrast: list[dict]) -> None:
    if not layout.get("found"):
        failures.append(f"{label}: dismiss modal missing")
        return
    vw = layout["viewport"]["w"]
    vh = layout["viewport"]["h"]
    modal = layout["modal"]
    if layout["docOverflow"] > 0 or layout["bodyOverflow"] > 0:
        failures.append(f"{label}: document overflow doc={layout['docOverflow']} body={layout['bodyOverflow']}")
    if modal["left"] < -1 or modal["right"] > vw + 1 or modal["top"] < -1 or modal["bottom"] > vh + 1:
        failures.append(f"{label}: dismiss modal outside viewport {modal} in {vw}x{vh}")
    if vw <= 420 and (modal["left"] < 7 or modal["right"] > vw - 7):
        failures.append(f"{label}: dismiss modal lacks 8px side margins at {vw}px ({modal['left']}..{modal['right']})")
    if layout["modalScrollWidth"] > layout["modalClientWidth"] + 1:
        failures.append(
            f"{label}: dismiss modal horizontal overflow ({layout['modalScrollWidth']} > {layout['modalClientWidth']})"
        )
    header = layout.get("header")
    footer = layout.get("footer")
    body = layout.get("body")
    if not header or not footer or not body:
        failures.append(f"{label}: dismiss modal chrome missing (header/footer/body)")
        return
    if not _inside_rect(header, modal) or not _inside_rect(footer, modal):
        failures.append(f"{label}: dismiss header/footer outside modal")
    if header["bottom"] > body["top"] + 1.5:
        failures.append(f"{label}: dismiss header overlaps body ({header['bottom']} > {body['top']})")
    if body["bottom"] > footer["top"] + 1.5:
        failures.append(f"{label}: dismiss body overlaps footer ({body['bottom']} > {footer['top']})")
    if footer["bottom"] > modal["bottom"] + 1.5:
        failures.append(f"{label}: dismiss footer below modal ({footer['bottom']} > {modal['bottom']})")
    scroll = layout["scroll"]
    if scroll["overflowY"] not in ("auto", "scroll"):
        failures.append(f"{label}: dismiss body overflow-y={scroll['overflowY']!r}")
    if scroll["scrollWidth"] > scroll["clientWidth"] + 2:
        failures.append(f"{label}: dismiss body horizontal overflow ({scroll['scrollWidth']} > {scroll['clientWidth']})")
    if scroll["scrollHeight"] <= scroll["clientHeight"] + 1:
        failures.append(
            f"{label}: dismiss body did not enter local-scroll mode with both folds expanded "
            f"({scroll['scrollHeight']} <= {scroll['clientHeight']})"
        )
    if scroll["scrollTopMoved"] <= 0:
        failures.append(f"{label}: dismiss body could not scroll locally")
    if not scroll["scrollStable"]:
        failures.append(f"{label}: scrolling dismiss body moved fixed header/footer")

    title = layout.get("title")
    meta = layout.get("meta")
    meta_span = layout.get("metaSpan")
    snippet = layout.get("snippet")
    for name, node in (("title", title), ("meta", meta), ("metaSpan", meta_span), ("snippet", snippet)):
        if not node:
            failures.append(f"{label}: long {name} element missing")
            continue
        if node["rect"]["width"] <= 0:
            failures.append(f"{label}: long {name} has zero width")
        if node["scrollWidth"] > node["clientWidth"] + 2:
            failures.append(
                f"{label}: long {name} overflows horizontally ({node['scrollWidth']} > {node['clientWidth']})"
            )
        if node["rect"]["right"] > modal["right"] + 1 or node["rect"]["left"] < modal["left"] - 1:
            failures.append(f"{label}: long {name} leaves modal bounds")
    if title and title["rect"]["height"] <= 22:
        failures.append(f"{label}: long title did not wrap (height={title['rect']['height']})")
    if snippet and snippet["rect"]["height"] <= 18:
        failures.append(f"{label}: long snippet did not wrap (height={snippet['rect']['height']})")

    chips = layout.get("chips") or []
    if len(chips) != 3:
        failures.append(f"{label}: expected 3 reason chips, got {len(chips)}")
    for chip in chips:
        if chip["text"] not in ("他人负责的分工", "无需我跟进", "纯背景/通知"):
            failures.append(f"{label}: unexpected chip text {chip['text']!r}")
        if chip["clipped"]:
            failures.append(f"{label}: chip clipped {chip['text']!r}")
        if chip["rect"]["left"] < modal["left"] - 1 or chip["rect"]["right"] > modal["right"] + 1:
            failures.append(f"{label}: chip outside modal {chip['text']!r}")

    folds = layout.get("folds") or []
    if len(folds) != 2:
        failures.append(f"{label}: expected 2 dismiss folds, got {len(folds)}")
    else:
        chat, more = folds[0], folds[1]
        if chat["expanded"] != "true" or more["expanded"] != "true":
            failures.append(f"{label}: both folds must be expanded together ({chat['expanded']}, {more['expanded']})")
        if not chat["triggerText"].startswith("▾ 关联聊天 · ") or "条" not in chat["triggerText"]:
            failures.append(f"{label}: chat fold label missing count ({chat['triggerText']!r})")
        if not more["triggerText"].startswith("▾ 更多降噪选项"):
            failures.append(f"{label}: more fold label unexpected ({more['triggerText']!r})")
        for index, fold in enumerate(folds):
            if not fold["panel"] or fold["panel"]["width"] <= 0:
                failures.append(f"{label}: fold {index} panel missing")
            elif fold["panelScrollWidth"] > fold["panelClientWidth"] + 2:
                failures.append(
                    f"{label}: fold {index} panel horizontal overflow "
                    f"({fold['panelScrollWidth']} > {fold['panelClientWidth']})"
                )

    for control in layout.get("controls") or []:
        if control["clipped"]:
            failures.append(f"{label}: clipped dismiss control {control['text']!r}")
        if control["rect"]["left"] < modal["left"] - 1 or control["rect"]["right"] > modal["right"] + 1:
            failures.append(f"{label}: dismiss control outside modal {control['text']!r}")
        if control["rect"]["right"] > vw + 1 or control["rect"]["left"] < -1:
            failures.append(f"{label}: dismiss control horizontally offscreen {control['text']!r}")
    close_buttons = [c for c in layout.get("controls") or [] if c.get("ariaLabel") == "关闭非待办窗口"]
    if not close_buttons:
        failures.append(f"{label}: dismiss close button missing")
    else:
        close = close_buttons[0]["rect"]
        if close["right"] > modal["right"] + 1 or modal["right"] - close["right"] > 14:
            failures.append(f"{label}: dismiss close button not right aligned ({close['right']} vs {modal['right']})")
        if close["left"] < modal["left"] + modal["width"] * 0.6:
            failures.append(f"{label}: dismiss close button not in header right area")
    if scheme == "dark" and not contrast:
        failures.append(f"{label}: dark dismiss contrast results missing")


def _check_manager_layout(layout: dict, label: str, scheme: str, failures: list[str], contrast: list[dict]) -> None:
    if not layout.get("found"):
        failures.append(f"{label}: feedback manager missing")
        return
    vw = layout["viewport"]["w"]
    vh = layout["viewport"]["h"]
    modal = layout["modal"]
    if layout["docOverflow"] > 0 or layout["bodyOverflow"] > 0:
        failures.append(f"{label}: manager document overflow doc={layout['docOverflow']} body={layout['bodyOverflow']}")
    if layout.get("insideSettings") or layout.get("settingsAncestor"):
        failures.append(f"{label}: feedback manager mounted inside settings scroll/transform container")
    if modal["left"] < -1 or modal["right"] > vw + 1 or modal["top"] < -1 or modal["bottom"] > vh + 1:
        failures.append(f"{label}: manager outside viewport {modal} in {vw}x{vh}")
    if vw <= 420 and (modal["left"] < 7 or modal["right"] > vw - 7):
        failures.append(f"{label}: manager lacks 8px side margins at {vw}px ({modal['left']}..{modal['right']})")
    for ancestor in layout.get("ancestors") or []:
        if ancestor["transform"] not in ("none", ""):
            failures.append(f"{label}: manager ancestor transform clips/hijacks ({ancestor['cls']})")
        if ancestor["contain"] not in ("none", "") or ancestor["clipPath"] not in ("none", "") or ancestor["filter"] not in ("none", "") or ancestor["perspective"] not in ("none", ""):
            failures.append(f"{label}: manager ancestor containing/clipping property ({ancestor['cls']})")
        clips = any(
            value in ("hidden", "clip", "auto", "scroll")
            for value in (ancestor["overflow"], ancestor["overflowX"], ancestor["overflowY"])
        )
        # The untransformed root app shell uses overflow hidden for window
        # chrome; the fixed backdrop/modal live in the viewport containing
        # block and are not clipped by it (transformed ancestors are rejected
        # above). Settings/scroll clipping is rejected via insideSettings.
        is_root_shell = "qq-main-app" in (ancestor.get("cls") or "")
        if clips and not is_root_shell and not _inside_rect(modal, ancestor["rect"], tolerance=1.5):
            failures.append(
                f"{label}: manager clipped by ancestor {ancestor['cls']!r} "
                f"({modal['left']}..{modal['right']} vs {ancestor['rect']['left']}..{ancestor['rect']['right']})"
            )
    header = layout.get("header")
    footer = layout.get("footer")
    body = layout.get("body")
    bar = layout.get("bar")
    if not header or not footer or not body or not bar:
        failures.append(f"{label}: manager chrome missing")
        return
    if not _inside_rect(header, modal) or not _inside_rect(footer, modal) or not _inside_rect(bar, modal):
        failures.append(f"{label}: manager header/bar/footer outside modal")
    if header["bottom"] > bar["top"] + 1.5 or bar["bottom"] > body["top"] + 1.5:
        failures.append(f"{label}: manager toolbar overlaps body")
    if body["bottom"] > footer["top"] + 1.5 or footer["bottom"] > modal["bottom"] + 1.5:
        failures.append(f"{label}: manager footer overlaps/clips body ({body['bottom']} > {footer['top']})")
    scroll = layout["scroll"]
    if scroll["overflowY"] not in ("auto", "scroll"):
        failures.append(f"{label}: manager body overflow-y={scroll['overflowY']!r}")
    if scroll["scrollWidth"] > scroll["clientWidth"] + 2:
        failures.append(f"{label}: manager body horizontal overflow ({scroll['scrollWidth']} > {scroll['clientWidth']})")
    if scroll["scrollHeight"] <= scroll["clientHeight"] + 1:
        failures.append(
            f"{label}: manager body did not scroll locally ({scroll['scrollHeight']} <= {scroll['clientHeight']})"
        )
    if scroll["scrollTopMoved"] <= 0:
        failures.append(f"{label}: manager body could not scroll locally")
    if not scroll["scrollStable"]:
        failures.append(f"{label}: scrolling manager body moved header/footer")

    for control in layout.get("controls") or []:
        if control["clipped"]:
            failures.append(f"{label}: clipped manager control {control['text']!r}")
        if control["rect"]["left"] < modal["left"] - 1 or control["rect"]["right"] > modal["right"] + 1:
            failures.append(f"{label}: manager control outside modal {control['text']!r}")
        if control["rect"]["right"] > vw + 1 or control["rect"]["left"] < -1:
            failures.append(f"{label}: manager control horizontally offscreen {control['text']!r}")
    search = layout.get("search")
    group_filter = layout.get("groupFilter")
    if not search or not group_filter:
        failures.append(f"{label}: manager search/group filter missing")
    else:
        for item in (search, group_filter):
            if item["left"] < modal["left"] - 1 or item["right"] > modal["right"] + 1:
                failures.append(f"{label}: manager filter control outside modal")
            if item["right"] > vw + 1:
                failures.append(f"{label}: manager filter control offscreen")

    row = layout.get("row")
    main = layout.get("main")
    actions = layout.get("actions")
    if not row or not main or not actions:
        failures.append(f"{label}: feedback row missing")
    else:
        if row["scrollWidth"] > row["clientWidth"] + 2:
            failures.append(f"{label}: feedback row horizontal overflow ({row['scrollWidth']} > {row['clientWidth']})")
        if not _inside_rect(actions["rect"], row["rect"], tolerance=2):
            failures.append(f"{label}: feedback actions outside row")
        if actions["scrollWidth"] > actions["clientWidth"] + 2:
            failures.append(
                f"{label}: feedback actions overflow ({actions['scrollWidth']} > {actions['clientWidth']})"
            )
        if vw <= 420:
            if actions["rect"]["top"] < main["rect"]["bottom"] - 1:
                failures.append(f"{label}: narrow manager actions did not wrap below content")
            if abs(actions["rect"]["width"] - row["rect"]["width"]) > 24:
                failures.append(f"{label}: narrow manager actions not full-width ({actions['rect']['width']} vs {row['rect']['width']})")
        for name, node in (("title", layout.get("title")), ("group", layout.get("group")), ("reason", layout.get("reason"))):
            if not node:
                failures.append(f"{label}: feedback {name} missing")
                continue
            if node["scrollWidth"] > node["clientWidth"] + 2:
                failures.append(
                    f"{label}: feedback {name} overflows horizontally ({node['scrollWidth']} > {node['clientWidth']})"
                )
            if node["rect"]["right"] > row["rect"]["right"] + 1 or node["rect"]["left"] < row["rect"]["left"] - 1:
                failures.append(f"{label}: feedback {name} leaves row bounds")
    buttons = layout.get("buttons") or []
    if "重新关联聊天" not in buttons:
        failures.append(f"{label}: manager recapture action missing for reason_only record")
    if scheme == "dark" and not contrast:
        failures.append(f"{label}: dark manager contrast results missing")


def _feedback_ime_check(page, label: str, report: dict, failures: list[str]) -> None:
    result: dict = {"label": label}
    report["feedback_ime"] = result
    dismiss = page.locator(".qq-dismiss-modal")
    reason = page.locator("#dismiss-reason")
    result["initial_focus"] = page.evaluate(
        "() => document.activeElement ? (document.activeElement.id || document.activeElement.tagName) : ''"
    )
    if result["initial_focus"] != "dismiss-reason":
        failures.append(f"{label}: initial focus is {result['initial_focus']!r}, expected dismiss-reason")

    reason.fill("组合输入测试")
    page.evaluate(
        """() => {
          const el = document.querySelector('#dismiss-reason');
          if (el) el.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true, data: 'ce' }));
        }"""
    )
    page.keyboard.press("Enter")
    page.wait_for_timeout(180)
    still_open_plain = dismiss.count() == 1 and dismiss.is_visible()
    page.keyboard.press("Meta+Enter")
    page.wait_for_timeout(260)
    still_open_meta = dismiss.count() == 1 and dismiss.is_visible()
    result["composition_plain_enter_blocked"] = still_open_plain
    result["composition_meta_enter_blocked"] = still_open_meta
    if not still_open_plain:
        failures.append(f"{label}: Enter during IME composition submitted/closed the dialog")
    if not still_open_meta:
        failures.append(f"{label}: Cmd+Enter during IME composition submitted/closed the dialog")
    page.evaluate(
        """() => {
          const el = document.querySelector('#dismiss-reason');
          if (el) el.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: 'ce' }));
        }"""
    )
    page.wait_for_timeout(60)

    reason.fill("第一行")
    reason.focus()
    page.keyboard.press("Enter")
    page.keyboard.type("第二行")
    page.wait_for_timeout(120)
    value_after_enter = reason.input_value()
    result["plain_enter_value"] = value_after_enter
    result["plain_enter_stayed_open"] = dismiss.count() == 1 and dismiss.is_visible()
    if value_after_enter != "第一行\n第二行" or not result["plain_enter_stayed_open"]:
        failures.append(f"{label}: plain Enter did not insert newline (value={value_after_enter!r})")

    page.locator(".qq-dismiss-fold__trigger").nth(1).click()
    keyword = page.locator("#dismiss-noise-keyword")
    keyword.fill("组合关键词")
    keyword.focus()
    page.evaluate(
        """() => {
          const el = document.querySelector('#dismiss-noise-keyword');
          if (el) el.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true, data: 'ce' }));
        }"""
    )
    page.keyboard.press("Enter")
    page.wait_for_timeout(220)
    keyword_stayed_open = dismiss.count() == 1 and dismiss.is_visible()
    keyword_value = keyword.input_value()
    result["keyword_composition_enter_blocked"] = keyword_stayed_open and keyword_value == "组合关键词"
    if not keyword_stayed_open:
        failures.append(f"{label}: Enter during keyword IME composition submitted the form")
    if keyword_value != "组合关键词":
        failures.append(f"{label}: keyword input changed during composition ({keyword_value!r})")
    page.evaluate(
        """() => {
          const el = document.querySelector('#dismiss-noise-keyword');
          if (el) el.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true, data: 'ce' }));
        }"""
    )
    page.wait_for_timeout(60)

    reason.focus()
    page.keyboard.press("Meta+Enter")
    page.wait_for_selector(".qq-undo-bar", state="visible", timeout=6000)
    observed_at = time.time()
    undo = page.evaluate(UNDO_BAR_JS)
    timer = undo.get("timer") or {}
    result["meta_enter_submitted"] = bool(undo.get("found"))
    result["undo_timer_duration_ms"] = timer.get("inlineDurationMs")
    result["undo_timer_observed_delay_ms"] = timer.get("inlineDelayMs")
    if not undo.get("found"):
        failures.append(f"{label}: Cmd+Enter did not submit the dismiss form")
        return
    if abs(float(timer.get("inlineDurationMs") or 0) - 8000.0) > 1.0:
        failures.append(f"{label}: UndoBar duration expected 8000ms, got {timer.get('inlineDurationMs')}")
    try:
        page.wait_for_selector(".qq-undo-bar", state="detached", timeout=10000)
    except Exception as exc:
        failures.append(f"{label}: UndoBar did not expire within timeout: {exc}")
        return
    elapsed = (time.time() - observed_at) * 1000.0
    observed_delay = abs(float(timer.get("inlineDelayMs") or 0))
    total_ms = elapsed + observed_delay
    result["undo_expire_elapsed_ms"] = round(elapsed)
    result["undo_expire_total_ms"] = round(total_ms)
    if total_ms < 7000 or total_ms > 9500:
        failures.append(f"{label}: UndoBar visible window off expected 8000ms (total={total_ms:.0f}ms)")
    toast_texts = page.evaluate("() => Array.from(document.querySelectorAll('.qq-toast')).map(e => (e.textContent||'').trim())")
    trailing = [text for text in toast_texts if "已标记为非待办" in text]
    if trailing:
        failures.append(f"{label}: redundant dismiss toast after countdown ({trailing})")


def run_feedback_audit(browser, base_url: str, report: dict, failures: list[str]) -> None:
    print("ui_motion_audit: [7/7] dismiss feedback dialog / manager / UndoBar audit")
    results: list[dict] = []
    report["feedback_ui"] = results
    for scheme in ("light", "dark"):
        for name, width, height in FEEDBACK_VIEWPORTS:
            label = f"feedback:{scheme}:{name}"
            ctx = browser.new_context(device_scale_factor=2, color_scheme=scheme)
            try:
                page = _open_page(
                    ctx,
                    base_url,
                    "#/main",
                    width,
                    height,
                    label,
                    report["console_errors"],
                    report["page_errors"],
                    wait_selector=".qq-task-card",
                )
                page.wait_for_timeout(220)
                noise_btn = page.locator('.qq-task-card[data-platform="wechat"] .qq-card-action--noise').first
                if noise_btn.count() == 0:
                    failures.append(f"{label}: no WeChat task dismiss button found")
                    page.close()
                    continue
                noise_btn.click()
                page.wait_for_selector('.qq-dismiss-modal[data-mode="v2"]', state="visible", timeout=5000)
                page.wait_for_timeout(260)

                pre = page.evaluate(
                    """() => {
                      const modal = document.querySelector('.qq-dismiss-modal');
                      if (!modal) return { found: false };
                      const triggers = Array.from(modal.querySelectorAll('.qq-dismiss-fold__trigger')).map((el) => (el.textContent || '').trim());
                      const chips = Array.from(modal.querySelectorAll('.qq-dismiss-chip')).map((el) => (el.textContent || '').trim());
                      const ta = modal.querySelector('#dismiss-reason');
                      const label = modal.querySelector('label[for="dismiss-reason"]');
                      return {
                        found: true,
                        triggers,
                        chips,
                        hasChatFoldBeforeReason: Boolean(modal.querySelector('.qq-dismiss-fold__trigger') && triggers.some((t) => t.includes('关联聊天'))),
                        placeholder: ta ? ta.getAttribute('placeholder') : '',
                        rows: ta ? ta.getAttribute('rows') : '',
                        reasonLabel: label ? (label.textContent || '').trim() : '',
                        activeId: document.activeElement ? document.activeElement.id : '',
                      };
                    }"""
                )
                if not pre.get("found"):
                    failures.append(f"{label}: dismiss modal disappeared before checks")
                    page.close()
                    continue
                if pre.get("activeId") != "dismiss-reason":
                    failures.append(f"{label}: default focus not on reason textarea ({pre.get('activeId')!r})")
                if pre.get("reasonLabel") != "原因（可选，供 AI 参考）":
                    failures.append(f"{label}: reason label mismatch {pre.get('reasonLabel')!r}")
                if pre.get("placeholder") != "例如：报价和合同由销售负责，我只负责技术方案":
                    failures.append(f"{label}: reason placeholder mismatch {pre.get('placeholder')!r}")
                if pre.get("rows") != "3":
                    failures.append(f"{label}: reason textarea rows expected 3, got {pre.get('rows')!r}")
                if sorted(pre.get("chips") or []) != sorted(["他人负责的分工", "无需我跟进", "纯背景/通知"]):
                    failures.append(f"{label}: reason chips mismatch {pre.get('chips')!r}")
                if pre.get("hasChatFoldBeforeReason"):
                    failures.append(f"{label}: chat fold should stay hidden before reason is filled")
                if (pre.get("triggers") or []) != ["▸ 更多降噪选项"]:
                    failures.append(f"{label}: more fold should default collapsed ({pre.get('triggers')!r})")

                reason = page.locator("#dismiss-reason")
                reason.fill(FEEDBACK_REASON_160)
                page.wait_for_timeout(140)
                filled = page.evaluate(
                    """() => {
                      const ta = document.querySelector('#dismiss-reason');
                      const counter = document.querySelector('.qq-dismiss-modal .qq-form-counter');
                      const triggers = Array.from(document.querySelectorAll('.qq-dismiss-modal .qq-dismiss-fold__trigger')).map((el) => (el.textContent || '').trim());
                      return {
                        value: ta ? ta.value : '',
                        codePoints: ta ? Array.from(ta.value).length : 0,
                        counter: counter ? (counter.textContent || '').trim() : '',
                        triggers,
                      };
                    }"""
                )
                if filled["codePoints"] != 160 or filled["counter"] != "160/160":
                    failures.append(
                        f"{label}: 160 code-point reason mishandled (len={filled['codePoints']}, counter={filled['counter']!r})"
                    )
                if filled["triggers"] != ["▸ 关联聊天", "▸ 更多降噪选项"]:
                    failures.append(f"{label}: collapse labels before expansion mismatch ({filled['triggers']!r})")

                page.locator(".qq-dismiss-modal .qq-dismiss-fold__trigger").nth(0).click()
                page.wait_for_function(
                    """() => {
                      const t = document.querySelectorAll('.qq-dismiss-modal .qq-dismiss-fold__trigger')[0];
                      return Boolean(t && /^▾ 关联聊天 · \\d+ 条$/.test((t.textContent || '').trim()));
                    }""",
                    timeout=5000,
                )
                page.wait_for_selector(".qq-dismiss-modal .qq-dismiss-snippet", state="visible", timeout=4000)
                page.locator(".qq-dismiss-modal .qq-dismiss-fold__trigger").nth(1).click()
                page.wait_for_timeout(140)
                keyword_input = page.locator("#dismiss-noise-keyword")
                keyword_input.fill(FEEDBACK_KEYWORD_64)
                page.wait_for_timeout(80)
                keyword_len = page.evaluate(
                    "() => Array.from(document.querySelector('#dismiss-noise-keyword').value).length"
                )
                if keyword_len != 64:
                    failures.append(f"{label}: keyword code-point clamp failed (len={keyword_len})")
                more_panel = page.locator(".qq-dismiss-modal .qq-dismiss-fold").nth(1)
                more_panel.locator('input[type="checkbox"]').first.check()
                page.wait_for_timeout(80)
                page.locator(".qq-dismiss-modal .qq-dismiss-fold__trigger").nth(1).click()
                page.wait_for_timeout(100)
                summary = page.evaluate(
                    """() => {
                      const triggers = Array.from(document.querySelectorAll('.qq-dismiss-modal .qq-dismiss-fold__trigger')).map((el) => (el.textContent || '').trim());
                      const expanded = Array.from(document.querySelectorAll('.qq-dismiss-modal .qq-dismiss-fold__trigger')).map((el) => el.getAttribute('aria-expanded'));
                      return { triggers, expanded };
                    }"""
                )
                expected_summary = "▸ 更多降噪选项 · 将屏蔽会话 · 将添加关键词"
                if summary["triggers"][1] != expected_summary:
                    failures.append(f"{label}: collapsed more-options summary mismatch {summary['triggers'][1]!r}")
                if summary["expanded"][0] != "true" or summary["expanded"][1] != "false":
                    failures.append(f"{label}: fold state after summary check unexpected ({summary['expanded']})")
                page.locator(".qq-dismiss-modal .qq-dismiss-fold__trigger").nth(1).click()
                page.wait_for_timeout(120)

                # Inject long anonymized title/chat/snippet text to stress wrapping in the real dialog.
                page.evaluate(
                    """(payload) => {
                      const modal = document.querySelector('.qq-dismiss-modal');
                      if (!modal) return;
                      const title = modal.querySelector('.qq-dismiss-task__title');
                      if (title) { title.textContent = payload.title; title.setAttribute('title', payload.title); }
                      const metaSpan = modal.querySelector('.qq-dismiss-task__meta span');
                      if (metaSpan) metaSpan.textContent = '来源会话：' + payload.chat;
                      const snippet = modal.querySelector('.qq-dismiss-snippet__text');
                      if (snippet) snippet.textContent = payload.snippet;
                    }""",
                    {"title": LONG_FEEDBACK_TITLE, "chat": LONG_FEEDBACK_CHAT, "snippet": LONG_FEEDBACK_SNIPPET},
                )
                page.wait_for_timeout(120)
                modal_layout = page.evaluate(DISMISS_LAYOUT_JS)
                modal_contrast = _check_feedback_button_contrast(
                    page, ".qq-dismiss-modal", f"{label}:dismiss-contrast", scheme, failures
                )
                _check_dismiss_layout(modal_layout, f"{label}:dismiss", scheme, failures, modal_contrast)
                modal_dom = _audit_dom(page, f"{label}:dismiss")
                if modal_dom["docOverflow"] > 0 or modal_dom["bodyOverflow"] > 0:
                    failures.append(
                        f"{label}: dismiss page overflow doc={modal_dom['docOverflow']} body={modal_dom['bodyOverflow']}"
                    )
                if modal_dom["clippedButtons"]:
                    failures.append(f"{label}: dismiss clippedButtons={modal_dom['clippedButtons'][:2]}")
                if modal_dom["offscreen"]:
                    failures.append(f"{label}: dismiss offscreen={modal_dom['offscreen'][:2]}")

                # Switch the dialog to reason-only before submit so the manager row exercises recapture.
                reason_only_cb = page.locator(".qq-dismiss-modal .qq-dismiss-check", has_text="仅保存原因").locator('input[type="checkbox"]')
                if reason_only_cb.count() == 0:
                    failures.append(f"{label}: reason-only checkbox missing in chat fold")
                else:
                    reason_only_cb.first.check()
                    page.wait_for_timeout(100)

                page.locator('.qq-dismiss-modal button[type="submit"]').click()
                page.wait_for_selector('.qq-dismiss-modal', state="detached", timeout=6000)
                page.wait_for_selector('.qq-undo-bar', state="visible", timeout=6000)
                page.wait_for_timeout(120)
                undo = page.evaluate(UNDO_BAR_JS)
                undo_timer = undo.get("timer") or {}
                if not undo.get("found"):
                    failures.append(f"{label}: UndoBar not shown after dismiss")
                else:
                    if undo.get("toastCount", 0) != 0 or any("已标记为非待办" in t for t in undo.get("toastTexts") or []):
                        failures.append(f"{label}: duplicate toast shown alongside UndoBar ({undo.get('toastTexts')})")
                    if undo.get("buttonText") != "撤销 (⌘Z)":
                        failures.append(f"{label}: UndoBar button label unexpected {undo.get('buttonText')!r}")
                    if undo.get("conflict") != "false":
                        failures.append(f"{label}: fresh UndoBar marked conflict")
                    if undo.get("opId") in ("", None):
                        failures.append(f"{label}: UndoBar lacks op id")
                    urect = undo.get("rect") or {}
                    if urect.get("left", 0) < -1 or urect.get("right", 0) > width + 1:
                        failures.append(f"{label}: UndoBar horizontally offscreen")
                    if "qq-undo-countdown" not in (undo_timer.get("animationName") or ""):
                        failures.append(f"{label}: UndoBar timer animation missing ({undo_timer.get('animationName')!r})")
                    inline_dur = float(undo_timer.get("inlineDurationMs") or 0)
                    computed_dur = float(undo_timer.get("computedDurationMs") or 0)
                    inline_delay = float(undo_timer.get("inlineDelayMs") or 0)
                    computed_delay = float(undo_timer.get("computedDelayMs") or 0)
                    if not (0 < inline_dur <= 8000 + 1):
                        failures.append(f"{label}: UndoBar inline duration out of range ({inline_dur}ms)")
                    if abs(computed_dur - inline_dur) > 25:
                        failures.append(f"{label}: UndoBar computed duration {computed_dur}ms != inline {inline_dur}ms")
                    if inline_delay > 0 or computed_delay > 0:
                        failures.append(f"{label}: UndoBar animation delay not negative ({inline_delay}, {computed_delay})")
                    trect = undo_timer.get("rect") or {}
                    if trect.get("width", 0) <= 0 or trect.get("left", 0) < urect.get("left", 0) - 1 or trect.get("right", 0) > urect.get("right", 0) + 1:
                        failures.append(f"{label}: UndoBar timer bar outside bar bounds")
                    if undo_timer.get("transform") in (None, "", "none"):
                        failures.append(f"{label}: UndoBar timer not animated via transform")

                page.locator('.qq-toolbar__item[data-action="sync-settings"]').first.click()
                page.wait_for_selector(".qq-settings", state="visible", timeout=5000)
                page.wait_for_timeout(220)
                page.locator('[data-settings-tab="ai"]').first.click()
                page.wait_for_timeout(260)
                entry_text = page.evaluate(
                    """() => {
                      const row = document.querySelector('.qq-feedback-manage-row');
                      const btn = row ? row.querySelector('.qq-feedback-manage-row__btn') : null;
                      const undo = document.querySelector('.qq-undo-bar');
                      return {
                        row: row ? (row.textContent || '').trim() : '',
                        btn: btn ? (btn.textContent || '').trim() : '',
                        undoPresent: Boolean(undo),
                        undoOp: undo ? undo.getAttribute('data-op-id') || '' : '',
                      };
                    }"""
                )
                if "非待办记录 · 1 条" not in entry_text["row"] or entry_text["btn"] != "管理记录 ›":
                    failures.append(f"{label}: settings feedback entry mismatch ({entry_text['row']!r})")
                if not entry_text["undoPresent"]:
                    failures.append(f"{label}: UndoBar lost after navigating to Settings")
                elif undo.get("found") and entry_text["undoOp"] != undo.get("opId"):
                    failures.append(f"{label}: UndoBar op changed across Settings navigation")

                page.locator(".qq-feedback-manage-row__btn").click()
                page.wait_for_selector(".qq-feedback-manager", state="visible", timeout=5000)
                page.wait_for_selector(".qq-feedback-row", state="visible", timeout=5000)
                page.wait_for_timeout(260)
                page.evaluate(
                    """(payload) => {
                      const row = document.querySelector('.qq-feedback-row');
                      if (!row) return;
                      const title = row.querySelector('.qq-feedback-row__title');
                      const group = row.querySelector('.qq-feedback-row__group');
                      const reason = row.querySelector('.qq-feedback-row__reason');
                      if (title) title.textContent = payload.title;
                      if (group) group.textContent = payload.chat;
                      if (reason) reason.textContent = payload.reason;
                    }""",
                    {"title": LONG_FEEDBACK_TITLE, "chat": LONG_FEEDBACK_CHAT, "reason": LONG_FEEDBACK_REASON},
                )
                page.wait_for_timeout(120)
                manager_layout = page.evaluate(MANAGER_LAYOUT_JS)
                manager_contrast = _check_feedback_button_contrast(
                    page, ".qq-feedback-manager", f"{label}:manager-contrast", scheme, failures
                )
                _check_manager_layout(manager_layout, f"{label}:manager", scheme, failures, manager_contrast)
                manager_dom = _audit_dom(page, f"{label}:manager")
                if manager_dom["docOverflow"] > 0 or manager_dom["bodyOverflow"] > 0:
                    failures.append(
                        f"{label}: manager page overflow doc={manager_dom['docOverflow']} body={manager_dom['bodyOverflow']}"
                    )
                if manager_dom["clippedButtons"]:
                    failures.append(f"{label}: manager clippedButtons={manager_dom['clippedButtons'][:2]}")
                if manager_dom["offscreen"]:
                    failures.append(f"{label}: manager offscreen={manager_dom['offscreen'][:2]}")

                results.append(
                    {
                        "label": label,
                        "scheme": scheme,
                        "viewport": name,
                        "dismiss": {
                            "modal": modal_layout.get("modal"),
                            "bodyScroll": modal_layout.get("scroll"),
                            "foldTriggers": [f.get("triggerText") for f in modal_layout.get("folds") or []],
                            "contrastMin": min([c["ratio"] for c in modal_contrast] or [0]),
                        },
                        "undo": {
                            "found": undo.get("found"),
                            "durationMs": undo_timer.get("inlineDurationMs"),
                            "computedDurationMs": undo_timer.get("computedDurationMs"),
                            "delayMs": undo_timer.get("inlineDelayMs"),
                        },
                        "manager": {
                            "modal": manager_layout.get("modal"),
                            "bodyScroll": manager_layout.get("scroll"),
                            "buttons": manager_layout.get("buttons"),
                            "contrastMin": min([c["ratio"] for c in manager_contrast] or [0]),
                            "insideSettings": manager_layout.get("insideSettings"),
                        },
                    }
                )
                print(
                    f"ui_motion_audit: {label} -> dismiss-scroll={modal_layout.get('scroll', {}).get('scrollHeight')}/{modal_layout.get('scroll', {}).get('clientHeight')} "
                    f"undo={undo_timer.get('inlineDurationMs')}ms manager-scroll={manager_layout.get('scroll', {}).get('scrollHeight')}/{manager_layout.get('scroll', {}).get('clientHeight')} "
                    f"contrast={min([c['ratio'] for c in modal_contrast + manager_contrast] or [0]):.2f}"
                )

                page.keyboard.press("Escape")
                page.wait_for_selector(".qq-feedback-manager", state="detached", timeout=4000)
                page.wait_for_timeout(120)
                focus_after = page.evaluate(
                    """() => {
                      const el = document.activeElement;
                      return el ? { tag: el.tagName, cls: typeof el.className === 'string' ? el.className : '', text: (el.textContent || '').trim() } : null;
                    }"""
                )
                results[-1]["focusRestored"] = focus_after
                if not focus_after or "qq-feedback-manage-row__btn" not in (focus_after.get("cls") or ""):
                    failures.append(f"{label}: focus not returned to management entry after closing manager ({focus_after})")
                page.close()
            except Exception as exc:
                failures.append(f"{label}: {type(exc).__name__}: {exc}")
                print(f"ui_motion_audit: {label} FAILED: {exc}")
            finally:
                ctx.close()


def run_feedback_ime_audit(browser, base_url: str, report: dict, failures: list[str]) -> None:
    print("ui_motion_audit: IME guard + UndoBar expiry audit")
    ctx = browser.new_context(device_scale_factor=2, color_scheme="light")
    try:
        page = _open_page(
            ctx,
            base_url,
            "#/main",
            1160,
            740,
            "feedback_ime",
            report["console_errors"],
            report["page_errors"],
            wait_selector=".qq-task-card",
        )
        page.wait_for_timeout(200)
        page.locator('.qq-task-card[data-platform="wechat"] .qq-card-action--noise').first.click()
        page.wait_for_selector('.qq-dismiss-modal[data-mode="v2"]', state="visible", timeout=5000)
        page.wait_for_timeout(200)
        _feedback_ime_check(page, "feedback_ime", report, failures)
        page.close()
    except Exception as exc:
        failures.append(f"feedback_ime: {type(exc).__name__}: {exc}")
        print(f"ui_motion_audit: feedback_ime FAILED: {exc}")
    finally:
        ctx.close()


def run_feedback_reduced_motion(browser, base_url: str, report: dict, failures: list[str]) -> None:
    print("ui_motion_audit: v2 feedback reduced-motion audit")
    result: dict = {}
    report["feedback_reduced_motion"] = result
    ctx = browser.new_context(device_scale_factor=2, reduced_motion="reduce", color_scheme="light")
    try:
        page = _open_page(
            ctx,
            base_url,
            "#/main",
            980,
            640,
            "feedback_reduced_motion",
            report["console_errors"],
            report["page_errors"],
            wait_selector=".qq-task-card",
        )
        page.wait_for_timeout(200)
        page.locator('.qq-task-card[data-platform="wechat"] .qq-card-action--noise').first.click()
        page.wait_for_selector('.qq-dismiss-modal[data-mode="v2"]', state="visible", timeout=5000)
        page.locator("#dismiss-reason").fill("减弱动效测试")
        page.locator(".qq-dismiss-modal .qq-dismiss-fold__trigger").nth(0).click()
        page.wait_for_selector(".qq-dismiss-modal .qq-dismiss-snippet", state="visible", timeout=4000)
        page.locator(".qq-dismiss-modal .qq-dismiss-fold__trigger").nth(1).click()
        page.wait_for_timeout(180)
        modal_styles = page.evaluate(
            """() => {
              const read = (sel) => {
                const el = document.querySelector(sel);
                if (!el) return null;
                const cs = getComputedStyle(el);
                return {
                  transitionDuration: cs.transitionDuration,
                  transitionProperty: cs.transitionProperty,
                  animationDuration: cs.animationDuration,
                  animationName: cs.animationName,
                };
              };
              return {
                matches: window.matchMedia('(prefers-reduced-motion: reduce)').matches,
                backdrop: read('.qq-dialog-backdrop'),
                modal: read('.qq-dismiss-modal'),
                chip: read('.qq-dismiss-chip'),
                fold: read('.qq-dismiss-fold__trigger'),
              };
            }"""
        )
        result["media_matches"] = modal_styles.get("matches")
        result["modal_durations"] = modal_styles
        if not modal_styles.get("matches"):
            failures.append("feedback_reduced_motion: reduced-motion media query did not match")
        for key in ("backdrop", "modal", "chip", "fold"):
            entry = modal_styles.get(key) or {}
            td = max(_durations(entry.get("transitionDuration", "0s")))
            ad = max(_durations(entry.get("animationDuration", "0s")))
            if td > 0.09:
                failures.append(f"feedback_reduced_motion: {key} transitionDuration too long ({entry.get('transitionDuration')})")
            if ad > 0.09:
                failures.append(f"feedback_reduced_motion: {key} animationDuration too long ({entry.get('animationDuration')})")
        modal_dom = _audit_dom(page, "feedback_reduced_motion:dismiss")
        if modal_dom["docOverflow"] > 0 or modal_dom["bodyOverflow"] > 0:
            failures.append(
                f"feedback_reduced_motion: dismiss overflow doc={modal_dom['docOverflow']} body={modal_dom['bodyOverflow']}"
            )
        if modal_dom["clippedButtons"]:
            failures.append(f"feedback_reduced_motion: dismiss clippedButtons={len(modal_dom['clippedButtons'])}")
        if modal_dom["offscreen"]:
            failures.append(f"feedback_reduced_motion: dismiss offscreen={len(modal_dom['offscreen'])}")

        page.locator('.qq-dismiss-modal button[type="submit"]').click()
        page.wait_for_selector(".qq-undo-bar", state="visible", timeout=6000)
        page.wait_for_timeout(100)
        undo_styles = page.evaluate(
            """() => {
              const read = (sel) => {
                const el = document.querySelector(sel);
                if (!el) return null;
                const cs = getComputedStyle(el);
                return { transitionDuration: cs.transitionDuration, animationDuration: cs.animationDuration };
              };
              return {
                timer: read('.qq-undo-bar__timer'),
                btn: read('.qq-undo-bar__btn'),
                close: read('.qq-undo-bar__close'),
                bar: read('.qq-undo-bar'),
              };
            }"""
        )
        result["undo_durations"] = undo_styles
        timer_entry = undo_styles.get("timer") or {}
        if max(_durations(timer_entry.get("animationDuration", "0s"))) > 0.09:
            failures.append(
                f"feedback_reduced_motion: UndoBar timer animationDuration too long ({timer_entry.get('animationDuration')})"
            )
        for key in ("btn", "close"):
            entry = undo_styles.get(key) or {}
            if max(_durations(entry.get("transitionDuration", "0s"))) > 0.09:
                failures.append(
                    f"feedback_reduced_motion: UndoBar {key} transitionDuration too long ({entry.get('transitionDuration')})"
                )

        page.locator('.qq-toolbar__item[data-action="sync-settings"]').first.click()
        page.wait_for_selector(".qq-settings", state="visible", timeout=5000)
        page.wait_for_timeout(150)
        page.locator('[data-settings-tab="ai"]').first.click()
        page.wait_for_timeout(200)
        entry_btn = page.evaluate(
            """() => {
              const el = document.querySelector('.qq-feedback-manage-row__btn');
              if (!el) return null;
              const cs = getComputedStyle(el);
              return { transitionDuration: cs.transitionDuration, animationDuration: cs.animationDuration };
            }"""
        )
        result["entry_btn_durations"] = entry_btn
        if entry_btn and max(_durations(entry_btn.get("transitionDuration", "0s"))) > 0.09:
            failures.append(
                f"feedback_reduced_motion: settings entry button transitionDuration too long ({entry_btn.get('transitionDuration')})"
            )
        page.locator(".qq-feedback-manage-row__btn").click()
        page.wait_for_selector(".qq-feedback-manager", state="visible", timeout=5000)
        page.wait_for_timeout(180)
        manager_styles = page.evaluate(
            """() => {
              const read = (sel) => {
                const el = document.querySelector(sel);
                if (!el) return null;
                const cs = getComputedStyle(el);
                return { transitionDuration: cs.transitionDuration, animationDuration: cs.animationDuration };
              };
              return {
                modal: read('.qq-feedback-manager'),
                btn: read('.qq-feedback-row__actions .qq-btn'),
              };
            }"""
        )
        result["manager_durations"] = manager_styles
        for key in ("modal", "btn"):
            entry = manager_styles.get(key) or {}
            td = max(_durations(entry.get("transitionDuration", "0s")))
            ad = max(_durations(entry.get("animationDuration", "0s")))
            if td > 0.09 or ad > 0.09:
                failures.append(
                    f"feedback_reduced_motion: manager {key} duration too long (t={entry.get('transitionDuration')}, a={entry.get('animationDuration')})"
                )
        manager_dom = _audit_dom(page, "feedback_reduced_motion:manager")
        if manager_dom["docOverflow"] > 0 or manager_dom["bodyOverflow"] > 0:
            failures.append(
                f"feedback_reduced_motion: manager overflow doc={manager_dom['docOverflow']} body={manager_dom['bodyOverflow']}"
            )
        if manager_dom["clippedButtons"]:
            failures.append(f"feedback_reduced_motion: manager clippedButtons={len(manager_dom['clippedButtons'])}")
        if manager_dom["offscreen"]:
            failures.append(f"feedback_reduced_motion: manager offscreen={len(manager_dom['offscreen'])}")
        print(
            f"ui_motion_audit: feedback-reduced-motion -> matches={modal_styles.get('matches')} "
            f"modalT={modal_styles.get('modal', {}).get('transitionDuration')} modalA={modal_styles.get('modal', {}).get('animationDuration')} "
            f"undoTimerA={timer_entry.get('animationDuration')}"
        )
        page.close()
    except Exception as exc:
        failures.append(f"feedback_reduced_motion: {type(exc).__name__}: {exc}")
        print(f"ui_motion_audit: feedback_reduced_motion FAILED: {exc}")
    finally:
        ctx.close()


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------


def main() -> int:
    parser = argparse.ArgumentParser(description="WeChime motion & interaction audit")
    parser.add_argument(
        "--pre-merge",
        action="store_true",
        help="Worker #3 isolated branch mode: skip three Worker #2 owned assertions with explicit SKIP lines",
    )
    args = parser.parse_args()
    pre_merge = args.pre_merge

    try:
        from playwright.sync_api import sync_playwright
    except ImportError:
        print("ui_motion_audit: playwright not installed in this Python interpreter", file=sys.stderr)
        return 2

    if not (APP_DIR / "dist" / "index.html").is_file():
        print("ui_motion_audit: app/dist missing; run `cd app && pnpm build` first", file=sys.stderr)
        return 2

    explicit_out = os.environ.get("UI_MOTION_OUT_DIR", "").strip()
    temp_dir = None
    if explicit_out:
        out_dir = Path(explicit_out)
        out_dir.mkdir(parents=True, exist_ok=True)
    else:
        temp_dir = Path(tempfile.mkdtemp(prefix="wx-todo-motion-audit-"))
        out_dir = temp_dir

    port = _free_port()
    base_url = f"http://127.0.0.1:{port}"
    srv = subprocess.Popen(
        ["pnpm", "preview", "--host", "127.0.0.1", "--port", str(port), "--strictPort"],
        cwd=str(APP_DIR),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    report: dict = {
        "mode": "pre-merge" if pre_merge else "strict",
        "out_dir": str(out_dir),
        "console_errors": [],
        "page_errors": [],
        "skipped": [],
        "css_checks": {},
        "benchmarks": {},
        "interruptibility": {},
        "reduced_motion": {},
        "matrix": [],
        "theme_guard": [],
        "mcp_settings": [],
        "feedback_ui": [],
        "feedback_ime": {},
        "feedback_reduced_motion": {},
    }
    failures: list[str] = []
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
            try:
                try:
                    run_css_transition_audit(browser, base_url, report, failures, pre_merge)
                except Exception as exc:
                    failures.append(f"css_audit: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: css_audit FAILED: {exc}")
                try:
                    _run_benchmark(
                        browser,
                        base_url,
                        report,
                        failures,
                        "A_50_active_flip",
                        50,
                        _benchmark_a_run,
                    )
                except Exception as exc:
                    failures.append(f"benchmark A: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: benchmark A FAILED: {exc}")
                try:
                    _run_benchmark(
                        browser,
                        base_url,
                        report,
                        failures,
                        "B_120_long_list",
                        120,
                        _benchmark_b_run,
                    )
                except Exception as exc:
                    failures.append(f"benchmark B: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: benchmark B FAILED: {exc}")
                try:
                    run_interruptibility(browser, base_url, report, failures, pre_merge)
                except Exception as exc:
                    failures.append(f"interruptibility: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: interruptibility FAILED: {exc}")
                try:
                    run_reduced_motion(browser, base_url, report, failures)
                except Exception as exc:
                    failures.append(f"reduced_motion: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: reduced_motion FAILED: {exc}")
                try:
                    run_matrix(browser, base_url, out_dir, report, failures)
                except Exception as exc:
                    failures.append(f"matrix: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: matrix FAILED: {exc}")
                try:
                    run_settings_mcp_audit(browser, base_url, report, failures)
                except Exception as exc:
                    failures.append(f"mcp_settings: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: mcp_settings FAILED: {exc}")
                try:
                    run_feedback_audit(browser, base_url, report, failures)
                except Exception as exc:
                    failures.append(f"feedback_ui: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: feedback_ui FAILED: {exc}")
                try:
                    run_feedback_ime_audit(browser, base_url, report, failures)
                except Exception as exc:
                    failures.append(f"feedback_ime: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: feedback_ime FAILED: {exc}")
                try:
                    run_feedback_reduced_motion(browser, base_url, report, failures)
                except Exception as exc:
                    failures.append(f"feedback_reduced_motion: {type(exc).__name__}: {exc}")
                    print(f"ui_motion_audit: feedback_reduced_motion FAILED: {exc}")
            finally:
                browser.close()
    finally:
        srv.terminate()
        try:
            srv.wait(timeout=3)
        except Exception:
            srv.kill()

    if report["console_errors"]:
        failures.append(f"console_errors={len(report['console_errors'])}")
    if report["page_errors"]:
        failures.append(f"page_errors={len(report['page_errors'])}")
    if pre_merge:
        expected_skips = 3
        if len(report["skipped"]) != expected_skips:
            failures.append(f"pre-merge expected {expected_skips} SKIP lines, got {len(report['skipped'])}")
    elif report["skipped"]:
        failures.append(f"strict mode must have zero skips, got {len(report['skipped'])}")

    print(json.dumps(report, ensure_ascii=False, indent=2))
    if temp_dir is not None and not failures:
        shutil.rmtree(temp_dir, ignore_errors=True)
    if failures:
        print("ui_motion_audit: FAILED -> " + "; ".join(failures), file=sys.stderr)
        return 1
    skip_note = f", {len(report['skipped'])} pre-merge skips" if pre_merge else ", 0 skips"
    print(
        f"ui_motion_audit: PASS ({len(report['matrix'])} matrix cells, "
        f"2 benchmarks, {len(report['console_errors'])} console errors{skip_note})"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
