import { usePresence } from '../../motion';
import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

interface BannerSnapshot {
  tone: 'mock' | 'offline';
  text: string;
  connectionError: string | null;
  previewToggleAllowed: boolean;
}

/**
 * Slim banner shown when the app is in Mock preview mode or while the live
 * core daemon is unreachable. Never blocks the UI — the workspace stays usable.
 */
export function ConnectionBanner() {
  const providerMode = useAppStore((state) => state.providerMode);
  const connected = useAppStore((state) => state.connected);
  const connectionError = useAppStore((state) => state.connectionError);
  const previewToggleAllowed = useAppStore((state) => state.previewToggleAllowed);
  const offlineBannerDismissed = useAppStore((state) => state.offlineBannerDismissed);
  const dismissOfflineBanner = useAppStore((state) => state.dismissOfflineBanner);
  const setPreviewMode = useAppStore((state) => state.setPreviewMode);
  const bootstrap = useAppStore((state) => state.bootstrap);

  const isMock = providerMode === 'mock';
  const isOffline = !isMock && !connected && !offlineBannerDismissed;
  const open = isMock || isOffline;
  const snapshot: BannerSnapshot | undefined = open
    ? isMock
      ? {
          tone: 'mock',
          text: '离线预览',
          connectionError: null,
          previewToggleAllowed,
        }
      : {
          tone: 'offline',
          text: connectionError ?? '核心服务未连接，正在自动重连…',
          connectionError,
          previewToggleAllowed,
        }
    : undefined;

  const presence = usePresence<BannerSnapshot>(open, { exitMs: 180, value: snapshot });
  const view = presence.presentValue;
  if (!presence.mounted || !view) return null;
  const exiting = presence.phase === 'exiting';

  if (view.tone === 'mock') {
    return (
      <div
        className="qq-banner qq-banner--mock qq-banner--compact"
        role="status"
        title="离线预览模式（Mock 数据），所有操作仅用于界面演示"
        data-phase={presence.phase}
        inert={exiting || undefined}
        aria-hidden={exiting || undefined}
        onTransitionEnd={presence.onTransitionEnd}
      >
        <span className="qq-banner__badge">MOCK</span>
        <span className="qq-banner__text">{view.text}</span>
        {view.previewToggleAllowed ? (
          <div className="qq-banner__actions">
            <button
              type="button"
              className="qq-banner__btn"
              disabled={exiting}
              onClick={() => void setPreviewMode(false)}
            >
              切换实时核心
            </button>
          </div>
        ) : null}
      </div>
    );
  }

  return (
    <div
      className="qq-banner qq-banner--offline"
      role="alert"
      data-phase={presence.phase}
      inert={exiting || undefined}
      aria-hidden={exiting || undefined}
      onTransitionEnd={presence.onTransitionEnd}
    >
      <span className="qq-banner__badge">离线</span>
      <span className="qq-banner__text" title={view.connectionError ?? undefined}>
        {view.text}
      </span>
      <div className="qq-banner__actions">
        {view.previewToggleAllowed ? (
          <button
            type="button"
            className="qq-banner__btn"
            disabled={exiting}
            onClick={() => void setPreviewMode(true)}
          >
            切回 Mock 预览
          </button>
        ) : null}
        <button type="button" className="qq-banner__btn" disabled={exiting} onClick={() => void bootstrap(true)}>
          重试
        </button>
        <button
          type="button"
          className="qq-banner__close"
          aria-label="关闭离线提示"
          disabled={exiting}
          onClick={dismissOfflineBanner}
        >
          <Glyph name="close" size={10} />
        </button>
      </div>
    </div>
  );
}

export default ConnectionBanner;
