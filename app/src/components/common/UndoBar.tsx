import { useEffect, useState } from 'react';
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
  useEffect(() => {
    if (!entry) return;
    const delay = Math.max(0, expiresAt - Date.now());
    const timer = setTimeout(() => setTick((value) => value + 1), delay);
    return () => clearTimeout(timer);
  }, [entry, expiresAt]);

  if (!presence.mounted || !entry) return null;
  if (expiresAt > 0 && Date.now() >= expiresAt) return null;
  const exiting = presence.phase === 'exiting';
  const durationMs =
    entry.kind === 'dismiss' && Number.isFinite(entry.durationMs) && entry.durationMs > 0
      ? entry.durationMs
      : DEFAULT_UNDO_DURATION_MS;
  const elapsedMs = Math.max(0, Math.min(durationMs, Date.now() - (expiresAt - durationMs)));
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
        style={{ animationDuration: `${durationMs}ms`, animationDelay: `-${elapsedMs}ms` }}
      />
    </div>
  );
}

export default UndoBar;
