import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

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
  const hostStatus = useAppStore((state) => state.hostStatus);
  const dismissOfflineBanner = useAppStore((state) => state.dismissOfflineBanner);
  const setPreviewMode = useAppStore((state) => state.setPreviewMode);
  const bootstrap = useAppStore((state) => state.bootstrap);

  if (providerMode === 'mock') {
    return (
      <div className="qq-banner qq-banner--mock" role="status">
        <span className="qq-banner__badge">MOCK</span>
        <span className="qq-banner__text">
          离线预览模式（Mock 数据）· 未连接本地核心服务，所有操作仅用于界面演示
        </span>
        {previewToggleAllowed ? (
          <div className="qq-banner__actions">
            <button type="button" className="qq-banner__btn" onClick={() => void setPreviewMode(false)}>
              切换实时核心
            </button>
          </div>
        ) : null}
      </div>
    );
  }

  if (connected || offlineBannerDismissed) return null;

  return (
    <div className="qq-banner qq-banner--offline" role="alert">
      <span className="qq-banner__badge">离线</span>
      <span className="qq-banner__text" title={connectionError ?? hostStatus?.socketPath ?? undefined}>
        {connectionError ?? '核心服务未连接，正在自动重连…'}
      </span>
      <div className="qq-banner__actions">
        {previewToggleAllowed ? (
          <button type="button" className="qq-banner__btn" onClick={() => void setPreviewMode(true)}>
            切回 Mock 预览
          </button>
        ) : null}
        <button type="button" className="qq-banner__btn" onClick={() => void bootstrap(true)}>
          重试
        </button>
        <button type="button" className="qq-banner__close" aria-label="关闭离线提示" onClick={dismissOfflineBanner}>
          <Glyph name="close" size={10} />
        </button>
      </div>
    </div>
  );
}
