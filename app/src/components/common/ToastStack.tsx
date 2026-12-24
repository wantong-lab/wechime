import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

export function ToastStack() {
  const toasts = useAppStore((state) => state.toasts);
  const dismissToast = useAppStore((state) => state.dismissToast);
  if (toasts.length === 0) return null;
  return (
    <div className="qq-toasts" role="region" aria-label="操作通知">
      {toasts.map((toast) => (
        <div key={toast.id} className={`qq-toast qq-toast--${toast.kind}`} role="status">
          <span className="qq-toast__icon" aria-hidden="true">
            <Glyph
              name={
                toast.kind === 'success'
                  ? 'done'
                  : toast.kind === 'error'
                    ? 'expired'
                    : toast.kind === 'warn'
                      ? 'advance'
                      : 'sparkle'
              }
              size={15}
            />
          </span>
          <span className="qq-toast__text">{toast.text}</span>
          <button type="button" className="qq-toast__close" aria-label="关闭通知" onClick={() => dismissToast(toast.id)}>
            <Glyph name="close" size={10} />
          </button>
        </div>
      ))}
    </div>
  );
}
