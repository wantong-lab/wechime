import { useEffect, useRef, useState } from 'react';
import { usePresence } from '../../motion';
import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

const DEFAULT_UNDO_DURATION_MS = 8000;

/** Retro QQ undo bar anchored to the bottom-center of the workspace. */
export function UndoBar() {
  const undoEntry = useAppStore((state) => state.undoEntry);
  const undoing = useAppStore((state) => state.undoing);
  const undoLast = useAppStore((state) => state.undoLast);
  const clearUndo = useAppStore((state) => state.clearUndo);
  const presence = usePresence(Boolean(undoEntry), { exitMs: 180, value: undoEntry });
  const entry = presence.presentValue;
  const [, setTick] = useState(0);

  const expiresAt = entry?.expiresAt ?? 0;
  const spanMs = entry
    ? Math.max(
        0,
        expiresAt -
          (Number.isFinite(entry.armedAt) && entry.armedAt > 0
            ? entry.armedAt
            : expiresAt -
              (entry.kind === 'dismiss' && Number.isFinite(entry.durationMs) && entry.durationMs > 0
                ? entry.durationMs
                : DEFAULT_UNDO_DURATION_MS)),
      )
    : 0;
  const timerKey = entry ? `${entry.opId}:${entry.armedAt}:${expiresAt}` : '';
  const anchorRef = useRef<{ key: string; mountedAt: number }>({ key: '', mountedAt: 0 });
  if (entry && anchorRef.current.key !== timerKey) {
    anchorRef.current = { key: timerKey, mountedAt: Date.now() };
  }
  // Capture the initial offset once per entry so React re-renders never shift
  // the CSS animation delay (which would jump the progress bar backwards).
  const initialDelayMs = entry
    ? Math.max(
        0,
        Math.min(
          spanMs,
          anchorRef.current.mountedAt -
            (Number.isFinite(entry.armedAt) && entry.armedAt > 0
              ? entry.armedAt
              : expiresAt - spanMs),
        ),
      )
    : 0;

  useEffect(() => {
    if (!entry) return;
    const delay = Math.max(0, expiresAt - Date.now());
    const timer = setTimeout(() => setTick((value) => value + 1), delay);
    return () => clearTimeout(timer);
  }, [entry?.opId, expiresAt]);

  if (!presence.mounted || !entry) return null;
  if (expiresAt > 0 && Date.now() >= expiresAt) return null;
  const exiting = presence.phase === 'exiting';
  const conflict = entry.kind === 'dismiss' && entry.conflict === true;
  const buttonLabel = conflict ? '仅恢复待办' : undoing ? '撤销中…' : '撤销 (⌘Z)';

  return (
    <div
      className={`qq-undo-bar${conflict ? ' qq-undo-bar--conflict' : ''}`}
      role="status"
      aria-live="polite"
      aria-label="撤销提示"
      data-phase={presence.phase}
      data-op-id={entry.opId}
      data-conflict={conflict ? 'true' : 'false'}
      data-armed-at={entry.armedAt}
      data-expires-at={expiresAt}
      inert={exiting || undefined}
      aria-hidden={exiting || undefined}
      onTransitionEnd={presence.onTransitionEnd}
    >
      <span className="qq-undo-bar__label" title={entry.label}>
        {entry.label}
      </span>
      <button
        type="button"
        className="qq-undo-bar__btn"
        disabled={undoing || exiting}
        onClick={() => void undoLast({ keepFeedback: conflict })}
      >
        {buttonLabel}
      </button>
      <button
        type="button"
        className="qq-undo-bar__close"
        aria-label="关闭撤销提示"
        title="关闭"
        disabled={exiting}
        onClick={clearUndo}
      >
        <Glyph name="close" size={10} />
      </button>
      {/* Keyed by opId so a rapid undo swap restarts the countdown at its deadline. */}
      <span
        key={entry.opId}
        className="qq-undo-bar__timer"
        aria-hidden="true"
        style={{ animationDuration: `${spanMs}ms`, animationDelay: `-${initialDelayMs}ms` }}
      />
    </div>
  );
}

export default UndoBar;
