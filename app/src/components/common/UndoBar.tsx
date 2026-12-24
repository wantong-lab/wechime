import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

/** Retro QQ undo bar anchored to the bottom-center of the workspace. */
export function UndoBar() {
  const undoEntry = useAppStore((state) => state.undoEntry);
  const undoing = useAppStore((state) => state.undoing);
  const undoLast = useAppStore((state) => state.undoLast);
  const clearUndo = useAppStore((state) => state.clearUndo);
  if (!undoEntry) return null;
  return (
    <div className="qq-undo-bar" role="status" aria-live="polite" aria-label="撤销提示">
      <span className="qq-undo-bar__label" title={undoEntry.label}>
        {undoEntry.label}
      </span>
      <button type="button" className="qq-undo-bar__btn" disabled={undoing} onClick={() => void undoLast()}>
        {undoing ? '撤销中…' : '撤销 (⌘Z)'}
      </button>
      <button type="button" className="qq-undo-bar__close" aria-label="关闭撤销提示" title="关闭" onClick={clearUndo}>
        <Glyph name="close" size={10} />
      </button>
    </div>
  );
}

export default UndoBar;
