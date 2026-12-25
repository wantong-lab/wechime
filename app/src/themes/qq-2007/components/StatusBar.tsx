import type { StatusBarProps } from '../../types';
import { Glyph } from '../icons';

export const RetroStatusBar = QQ2007StatusBar;

/** 26px icy blue classic QQ 2007 status bar. */
export function QQ2007StatusBar({ connected, mode, syncing, syncText, clock, version, themeLabel }: StatusBarProps) {
  const connClass = mode === 'mock' ? 'is-mock' : connected ? 'is-online' : 'is-offline';
  const connLabel = mode === 'mock' ? 'Mock 离线预览' : connected ? '本地服务已连接' : '本地服务未连接';
  const pulsing = syncing || (mode === 'live' && !connected);
  return (
    <footer className="qq-statusbar" role="contentinfo">
      <div className="qq-statusbar__left">
        <span
          className="qq-statusbar__item qq-statusbar__safe"
          title="仅读取本地微信数据，不修改微信、不发送消息"
          aria-label="仅读取本地微信数据"
        >
          <Glyph name="shield" size={14} />
        </span>
        <span className="qq-statusbar__sep" aria-hidden="true" />
        <span className={`qq-statusbar__item qq-statusbar__conn ${connClass}`} title={connLabel}>
          <span
            className={`qq-statusbar__dot${pulsing ? ' is-pulsing' : ''}${syncing ? ' is-syncing' : ''}`}
            aria-hidden="true"
            style={{
              position: 'relative',
              transition: 'transform var(--qq-dur-base) var(--qq-ease-spring), opacity var(--qq-dur-base) var(--qq-ease-spring)',
            }}
          >
            {pulsing ? (
              <span
                className="qq-statusbar__dot-ring"
                aria-hidden="true"
                style={{
                  position: 'absolute',
                  inset: -1,
                  borderRadius: '50%',
                  border: '1.5px solid currentColor',
                  animation: 'qq-pulse-ring 1.1s var(--qq-ease-spring-snappy) infinite',
                  pointerEvents: 'none',
                }}
              />
            ) : null}
          </span>
          <span>{connLabel}</span>
        </span>
        <span className="qq-statusbar__sep" aria-hidden="true" />
        <span className="qq-statusbar__item qq-statusbar__sync" title={syncText}>
          <Glyph name={syncing ? 'refresh' : 'sync'} size={12} className={syncing ? 'qq-spin' : undefined} />
          <span className="qq-statusbar__sync-text">{syncText}</span>
        </span>
      </div>
      <div className="qq-statusbar__right">
        <span className="qq-statusbar__theme">{themeLabel}</span>
        <span className="qq-statusbar__sep" aria-hidden="true" />
        <span className="qq-statusbar__clock">{clock}</span>
        <span className="qq-statusbar__version">v{version}</span>
      </div>
    </footer>
  );
}
