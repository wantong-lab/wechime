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
