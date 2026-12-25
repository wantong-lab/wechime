import { Fragment } from 'react';
import type { ToolbarAction, ToolbarProps } from '../../types';
import { Glyph, type GlyphName } from '../icons';

const ICON_FOR_ACTION: Record<string, GlyphName> = {
  sync: 'sync',
  lookback: 'lookback',
  new: 'new',
  tasks: 'tasks',
  chatsearch: 'search',
  settings: 'settings',
  database: 'database',
  bot: 'bot',
  'sync-settings': 'database',
  'ai-settings': 'bot',
  float: 'float',
  pill: 'pill',
};

const SEPARATOR_BEFORE = new Set(['new', 'tasks', 'float']);

export const RetroTopToolbar = QQ2007Toolbar;

/** Classic QQ 2007 Aero-glass toolbar with crisp custom SVG icons + labels. */
export function QQ2007Toolbar({ actions, onAction, syncing, progressPercent, onOpenPalette }: ToolbarProps) {
  return (
    <nav className="qq-toolbar" aria-label="主工具栏">
      <div className="qq-toolbar__inner">
        {actions.map((action: ToolbarAction, index: number) => {
          const icon = ICON_FOR_ACTION[action.icon] ?? 'tasks';
          const showSeparator = index > 0 && SEPARATOR_BEFORE.has(action.id);
          const busy = action.id === 'sync' && syncing;
          return (
            <Fragment key={action.id}>
              {showSeparator ? <span className="qq-toolbar__sep" aria-hidden="true" /> : null}
              <button
                type="button"
                className={`qq-toolbar__item${action.active ? ' is-active' : ''}${busy ? ' is-busy' : ''}`}
                onClick={() => onAction(action.id)}
                title={action.hint}
                disabled={action.disabled}
                data-action={action.id}
              >
                <span className="qq-toolbar__icon">
                  <Glyph name={icon} size={24} />
                </span>
                <span className="qq-toolbar__label">{action.label}</span>
                {busy ? <span className="qq-toolbar__spinner" aria-hidden="true" /> : null}
              </button>
            </Fragment>
          );
        })}
        <div className="qq-toolbar__spacer" />
        {onOpenPalette ? (
          <button
            type="button"
            className="qq-toolbar__cmd"
            onClick={onOpenPalette}
            title="打开命令面板（⌘K / Ctrl+K）"
            aria-label="打开命令面板"
            data-action="command-palette"
          >
            <Glyph name="search" size={13} />
            <span className="qq-toolbar__cmd-label">命令</span>
            <kbd className="qq-toolbar__cmd-kbd">⌘K</kbd>
          </button>
        ) : null}
        {syncing && typeof progressPercent === 'number' ? (
          <div className="qq-toolbar__progress" role="status" aria-live="polite">
            <span className="qq-toolbar__progress-track">
              <span
                className="qq-toolbar__progress-fill"
                data-scale-fill="true"
                style={{ transform: `scaleX(${Math.max(4, Math.min(100, progressPercent)) / 100})` }}
              />
            </span>
            <span className="qq-toolbar__progress-text">同步中 {Math.max(0, Math.min(100, progressPercent))}%</span>
          </div>
        ) : null}
      </div>
    </nav>
  );
}
