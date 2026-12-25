import { useCallback, useEffect, useRef } from 'react';
import type { MouseEvent as ReactMouseEvent, PointerEvent as ReactPointerEvent } from 'react';
import { useValueBump } from '../../../motion';
import type { FloatChromeProps, PillProps } from '../../types';
import { startWindowDragging } from '../../../utils/windowCommands';
import { EmblemIcon, Glyph } from '../icons';

/** Distance (px) a pointer must travel on the pill body before it becomes a window drag. */
const PILL_DRAG_THRESHOLD_PX = 4;

/**
 * Transparent rounded frame for the 380×600 always-on-top QQ 2007 friend-list
 * floating window. Applies opacity + zoom (85%–125%) without touching layout logic.
 */
export function QQ2007FloatChrome({ children, opacity = 1, zoom = 1 }: FloatChromeProps) {
  const safeZoom = Math.min(1.25, Math.max(0.85, zoom));
  return (
    <div className="qq-float-root" style={{ opacity: Math.min(1, Math.max(0.85, opacity)) }}>
      <div
        className="qq-float-scaler"
        style={{
          width: `${100 / safeZoom}%`,
          height: `${100 / safeZoom}%`,
          transform: `scale(${safeZoom})`,
        }}
      >
        <div className="qq-float-window">{children}</div>
      </div>
    </div>
  );
}

/** 148×42 glossy QQ 2007 blue glass capsule with online dot + live pending badge. */
export function QQ2007Pill({ todoCount, connected, syncing, mode, onRestore, onOpenMain }: PillProps) {
  const online = mode === 'mock' || connected;
  const badge = todoCount > 99 ? '99+' : String(todoCount);
  const badgeBump = useValueBump(badge);
  const title = todoCount > 0 ? `待办小蓝 · 还有 ${todoCount} 条待办 · 点击打开浮窗` : '待办小蓝 · 暂无待办 · 点击打开浮窗';

  // Set when a pointer drag on the pill body turns into a window drag, so the
  // follow-up click event does not also open the floating window.
  const suppressClickRef = useRef(false);
  const detachDragListenersRef = useRef<(() => void) | null>(null);
  const pillRef = useRef<HTMLDivElement | null>(null);
  const draggingCleanupRef = useRef<(() => void) | null>(null);

  const detachDragListeners = useCallback(() => {
    const detach = detachDragListenersRef.current;
    detachDragListenersRef.current = null;
    detach?.();
  }, []);

  /**
   * Direct-manipulation guard: `.is-dragging` zeroes every transition on the
   * pill subtree (motion.css) while the pointer owns the capsule, so transforms
   * track 1:1 with zero lag. Cleared on pointerup / pointercancel / blur /
   * unmount.
   */
  const endDragging = useCallback(() => {
    pillRef.current?.classList.remove('is-dragging');
    const cleanup = draggingCleanupRef.current;
    draggingCleanupRef.current = null;
    cleanup?.();
  }, []);

  const beginDragging = useCallback(() => {
    pillRef.current?.classList.add('is-dragging');
    if (draggingCleanupRef.current) return;
    const finish = () => {
      pillRef.current?.classList.remove('is-dragging');
      window.removeEventListener('pointerup', finish);
      window.removeEventListener('pointercancel', finish);
      window.removeEventListener('mouseup', finish);
      window.removeEventListener('blur', finish);
      if (draggingCleanupRef.current === finish) draggingCleanupRef.current = null;
    };
    window.addEventListener('pointerup', finish);
    window.addEventListener('pointercancel', finish);
    window.addEventListener('mouseup', finish);
    window.addEventListener('blur', finish);
    draggingCleanupRef.current = finish;
  }, []);

  // Always release any lingering window listeners if the pill unmounts mid-drag.
  useEffect(() => {
    return () => {
      detachDragListeners();
      endDragging();
    };
  }, [detachDragListeners, endDragging]);

  const handleGripMouseDown = (event: ReactMouseEvent<HTMLSpanElement>) => {
    if (event.button !== 0) return;
    beginDragging();
    void startWindowDragging();
  };

  const handleMainPointerDown = (event: ReactPointerEvent<HTMLButtonElement>) => {
    if (event.button !== 0) return;
    detachDragListeners();
    endDragging();
    suppressClickRef.current = false;
    beginDragging();

    const startX = event.clientX;
    const startY = event.clientY;
    const pointerId = event.pointerId;

    function detach() {
      window.removeEventListener('pointermove', handleMove);
      window.removeEventListener('pointerup', detach);
      window.removeEventListener('pointercancel', detach);
      if (detachDragListenersRef.current === detach) {
        detachDragListenersRef.current = null;
      }
    }

    function handleMove(moveEvent: PointerEvent) {
      if (typeof pointerId === 'number' && typeof moveEvent.pointerId === 'number' && moveEvent.pointerId !== pointerId) {
        return;
      }
      if (Math.hypot(moveEvent.clientX - startX, moveEvent.clientY - startY) < PILL_DRAG_THRESHOLD_PX) return;
      suppressClickRef.current = true;
      detach();
      void startWindowDragging();
    }

    window.addEventListener('pointermove', handleMove);
    window.addEventListener('pointerup', detach);
    window.addEventListener('pointercancel', detach);
    detachDragListenersRef.current = detach;
  };

  const handleMainClick = (event: ReactMouseEvent<HTMLButtonElement>) => {
    // Only suppress pointer-originated clicks: keyboard activation (Enter/Space)
    // produces a click with detail === 0 and must always restore, even when
    // WKWebView swallowed the trailing mouse click after a drag.
    const suppress = suppressClickRef.current && event.detail !== 0;
    suppressClickRef.current = false;
    if (suppress) {
      event.preventDefault();
      return;
    }
    onRestore();
  };

  const handleMainKeyDown = () => {
    // Any keyboard activation clears a stale drag-click suppression flag.
    suppressClickRef.current = false;
  };

  return (
    <div className="qq-pill-root">
      <div
        ref={pillRef}
        className={`qq-pill${online ? ' is-online' : ' is-offline'}${syncing ? ' is-syncing' : ''}`}
        data-mode={mode}
      >
        <span className="qq-pill__gloss" aria-hidden="true" />
        <span className="qq-pill__grip" data-tauri-drag-region title="拖动悬浮球" onMouseDown={handleGripMouseDown}>
          <EmblemIcon size={19} />
        </span>
        <button
          type="button"
          className="qq-pill__main"
          onClick={handleMainClick}
          onKeyDown={handleMainKeyDown}
          onPointerDown={handleMainPointerDown}
          title={title}
          aria-label={title}
        >
          <span className={`qq-pill__dot${online ? ' is-online' : ' is-offline'}`} aria-hidden="true" />
          <span className="qq-pill__label">待办</span>
          <span
            className={`qq-pill__badge${todoCount === 0 ? ' is-zero' : ''}${badgeBump ? ' is-bumping' : ''}`}
            style={badgeBump ? { display: 'inline-flex' } : undefined}
          >
            {badge}
          </span>
        </button>
        <button type="button" className="qq-pill__home" onClick={onOpenMain} title="打开主工作台" aria-label="打开主工作台">
          <Glyph name="open" size={11} />
        </button>
      </div>
    </div>
  );
}
