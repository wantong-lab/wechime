import { useCallback, useEffect, useRef, useState } from 'react';
import { usePresence } from '../../motion';
import { useAppStore, type Toast } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

interface ToastItemProps {
  toast: Toast;
  open: boolean;
  onDismiss: (id: string) => void;
  onExited: (id: string) => void;
}

function ToastItem({ toast, open, onDismiss, onExited }: ToastItemProps) {
  const presence = usePresence<Toast>(open, { exitMs: 180, value: toast });
  const view = presence.presentValue ?? toast;

  useEffect(() => {
    if (!open && !presence.mounted) onExited(toast.id);
  }, [open, presence.mounted, toast.id, onExited]);

  if (!presence.mounted) return null;
  const exiting = presence.phase === 'exiting' || !open;

  return (
    <div
      className={`qq-toast qq-toast--${view.kind}`}
      role="status"
      data-phase={presence.phase}
      data-toast-id={view.id}
      inert={exiting || undefined}
      aria-hidden={exiting || undefined}
      onTransitionEnd={presence.onTransitionEnd}
    >
      <span className="qq-toast__icon" aria-hidden="true">
        <Glyph
          name={
            view.kind === 'success'
              ? 'done'
              : view.kind === 'error'
                ? 'expired'
                : view.kind === 'warn'
                  ? 'advance'
                  : 'sparkle'
          }
          size={15}
        />
      </span>
      <span className="qq-toast__text">{view.text}</span>
      <button
        type="button"
        className="qq-toast__close"
        aria-label="关闭通知"
        disabled={exiting}
        onClick={() => onDismiss(view.id)}
      >
        <Glyph name="close" size={10} />
      </button>
    </div>
  );
}

/**
 * Toast stack with per-toast presence. Removed toasts remain mounted (frozen
 * snapshot of text/icon) until their exit transition completes.
 */
export function ToastStack() {
  const toasts = useAppStore((state) => state.toasts);
  const dismissToast = useAppStore((state) => state.dismissToast);
  const snapshotsRef = useRef(new Map<string, Toast>());
  const [, setVersion] = useState(0);

  for (const toast of toasts) snapshotsRef.current.set(toast.id, toast);

  const liveIds = new Set(toasts.map((toast) => toast.id));
  const entries: Array<{ toast: Toast; open: boolean }> = toasts.map((toast) => ({
    toast: snapshotsRef.current.get(toast.id) ?? toast,
    open: true,
  }));
  for (const [id, toast] of snapshotsRef.current) {
    if (!liveIds.has(id)) entries.push({ toast, open: false });
  }

  const handleExited = useCallback((id: string) => {
    if (snapshotsRef.current.delete(id)) setVersion((value) => value + 1);
  }, []);

  if (entries.length === 0) return null;

  return (
    <div className="qq-toasts" role="region" aria-label="操作通知">
      {entries.map((entry) => (
        <ToastItem
          key={entry.toast.id}
          toast={entry.toast}
          open={entry.open}
          onDismiss={dismissToast}
          onExited={handleExited}
        />
      ))}
    </div>
  );
}

export default ToastStack;
