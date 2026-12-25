import { usePresence } from '../../motion';
import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

/** Retro QQ undo bar anchored to the bottom-center of the workspace. */
export function UndoBar() {
  const undoEntry = useAppStore((state) => state.undoEntry);
  const undoing = useAppStore((state) => state.undoing);
  const undoLast = useAppStore((state) => state.undoLast);
  const clearUndo = useAppStore((state) => state.clearUndo);
  const presence = usePresence(Boolean(undoEntry), { exitMs: 180, value: undoEntry });
  const entry = presence.presentValue;

  if (!presence.mounted || !entry) return null;
  const exiting = presence.phase === 'exiting';

  return (
    <div
      className="qq-undo-bar"
      role="status"
      aria-live="polite"
      aria-label="撤销提示"
      data-phase={presence.phase}
      data-op-id={entry.opId}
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
        onClick={() => void undoLast()}
      >
        {undoing ? '撤销中…' : '撤销 (⌘Z)'}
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
      {/* Keyed by opId so a rapid undo swap restarts the 8s hairline countdown. */}
      <span key={entry.opId} className="qq-undo-bar__timer" aria-hidden="true" />
    </div>
  );
}

export default UndoBar;
