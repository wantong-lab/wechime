import type { TitleBarProps } from '../../types';
import { EmblemIcon, Glyph } from '../icons';

/**
 * QQ 2007 / Windows XP Luna glossy blue titlebar.
 * - `main`: emblem + title + subtitle + classic glossy min / max / coral close.
 * - `float`: compact QQ friend-panel titlebar with pin / collapse / open / hide.
 */
export function QQ2007TitleBar({
  variant,
  title,
  subtitle,
  pinned = true,
  onMinimize,
  onToggleMaximize,
  onClose,
  onTogglePin,
  onOpenMain,
  onCollapse,
}: TitleBarProps) {
  if (variant === 'float') {
    return (
      <header className="qq-titlebar qq-titlebar--float" data-tauri-drag-region>
        <div className="qq-titlebar__left" data-tauri-drag-region>
          <span className="qq-titlebar__emblem">
            <EmblemIcon size={18} />
          </span>
          <span className="qq-titlebar__title" data-tauri-drag-region>
            {title}
          </span>
        </div>
        <div className="qq-titlebar__drag-fill" data-tauri-drag-region />
        <div className="qq-titlebar__actions qq-titlebar__actions--float">
          <button
            type="button"
            className={`qq-float-btn qq-float-btn--pin${pinned ? ' is-active' : ''}`}
            title={pinned ? '取消置顶' : '置顶浮窗'}
            aria-label={pinned ? '取消置顶' : '置顶浮窗'}
            aria-pressed={pinned}
            onClick={onTogglePin}
          >
            <span
              className={`qq-pin-icon${pinned ? ' is-pinned' : ''}`}
              data-motion-travel
              style={{
                display: 'inline-grid',
                placeItems: 'center',
                transform: pinned ? 'rotate(0deg)' : 'rotate(-32deg)',
                transition: 'transform var(--qq-dur-base) var(--qq-ease-spring)',
              }}
            >
              <Glyph name="pin" size={14} />
            </span>
          </button>
          <button type="button" className="qq-float-btn" title="收起为边缘悬浮球" aria-label="收起为边缘悬浮球" onClick={onCollapse}>
            <Glyph name="collapse" size={14} />
          </button>
          <button type="button" className="qq-float-btn" title="打开主工作台" aria-label="打开主工作台" onClick={onOpenMain}>
            <Glyph name="open" size={13} />
          </button>
          <button type="button" className="qq-float-btn qq-float-btn--close" title="隐藏浮窗" aria-label="隐藏浮窗" onClick={onClose}>
            <Glyph name="close" size={12} />
          </button>
        </div>
      </header>
    );
  }

  return (
    <header className="qq-titlebar qq-titlebar--main" data-tauri-drag-region>
      <div className="qq-titlebar__left" data-tauri-drag-region>
        <span className="qq-titlebar__emblem">
          <EmblemIcon size={20} />
        </span>
        <span className="qq-titlebar__title" data-tauri-drag-region>
          {title}
        </span>
        {subtitle ? (
          <span className="qq-titlebar__subtitle" data-tauri-drag-region>
            {subtitle}
          </span>
        ) : null}
      </div>
      <div className="qq-titlebar__drag-fill" data-tauri-drag-region />
      <div className="qq-window-controls">
        <button type="button" className="qq-xp-btn qq-xp-btn--min" title="最小化" aria-label="最小化" onClick={onMinimize}>
          <Glyph name="minimize" size={12} />
        </button>
        <button type="button" className="qq-xp-btn qq-xp-btn--max" title="最大化 / 还原" aria-label="最大化或还原" onClick={onToggleMaximize}>
          <Glyph name="maximize" size={11} />
        </button>
        <button type="button" className="qq-xp-btn qq-xp-btn--close" title="隐藏主窗口到菜单栏" aria-label="隐藏主窗口" onClick={onClose}>
          <Glyph name="close" size={11} />
        </button>
      </div>
    </header>
  );
}
