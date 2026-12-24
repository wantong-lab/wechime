import type { FloatChromeProps, PillProps } from '../../types';
import { EmblemIcon, Glyph } from '../icons';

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
  const title = todoCount > 0 ? `待办小蓝 · 还有 ${todoCount} 条待办 · 点击打开浮窗` : '待办小蓝 · 暂无待办 · 点击打开浮窗';
  return (
    <div className="qq-pill-root">
      <div className={`qq-pill${online ? ' is-online' : ' is-offline'}${syncing ? ' is-syncing' : ''}`} data-mode={mode}>
        <span className="qq-pill__gloss" aria-hidden="true" />
        <span className="qq-pill__grip" data-tauri-drag-region title="拖动悬浮球">
          <EmblemIcon size={19} />
        </span>
        <button type="button" className="qq-pill__main" onClick={onRestore} title={title} aria-label={title}>
          <span className={`qq-pill__dot${online ? ' is-online' : ' is-offline'}`} aria-hidden="true" />
          <span className="qq-pill__label">待办</span>
          <span className={`qq-pill__badge${todoCount === 0 ? ' is-zero' : ''}`}>{badge}</span>
        </button>
        <button type="button" className="qq-pill__home" onClick={onOpenMain} title="打开主工作台" aria-label="打开主工作台">
          <Glyph name="open" size={11} />
        </button>
      </div>
    </div>
  );
}
