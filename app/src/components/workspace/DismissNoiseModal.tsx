import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type MouseEvent,
  type TransitionEvent,
} from 'react';
import type { Task } from '../../api/types';
import { useTopLayerEscape, type PresencePhase } from '../../motion';
import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

export interface DismissNoiseModalProps {
  task: Task;
  onClose: () => void;
  /** True while open; false during the presence exit phase. Defaults to `!exiting`. */
  open?: boolean;
  phase?: PresencePhase;
  exiting?: boolean;
  onTransitionEnd?: (event: TransitionEvent<HTMLElement>) => void;
}

/** Small Retro QQ dialog for marking a false-positive WeChat task as noise. */
export function DismissNoiseModal({
  task,
  onClose,
  open: openProp,
  phase,
  exiting: exitingProp,
  onTransitionEnd,
}: DismissNoiseModalProps) {
  const dismissTaskAsNoise = useAppStore((state) => state.dismissTaskAsNoise);
  const exiting = exitingProp ?? phase === 'exiting';
  const open = openProp ?? !exiting;

  const [muteChat, setMuteChat] = useState(false);
  const [noiseKeyword, setNoiseKeyword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [errorNonce, setErrorNonce] = useState(0);
  const [submitting, setSubmitting] = useState(false);
  const composingRef = useRef(false);

  const chatName = task.chatName?.trim() || task.chatId?.trim() || '未知群聊';
  const canMuteChat = Boolean(task.chatId || task.chatName);

  // Reset local form state whenever the target task changes or the dialog reopens.
  const [formTaskId, setFormTaskId] = useState(task.id);
  const [formOpen, setFormOpen] = useState(open);
  if (formTaskId !== task.id || formOpen !== open) {
    setFormTaskId(task.id);
    setFormOpen(open);
    if (open) {
      setMuteChat(false);
      setNoiseKeyword('');
      setError(null);
      setSubmitting(false);
    }
  }

  // Session generation guard: a slow dismiss for task A must never close task B.
  const sessionKey = `${task.id}:${open ? 'open' : 'closed'}`;
  const sessionRef = useRef({ key: sessionKey, gen: 0 });
  if (sessionRef.current.key !== sessionKey) {
    sessionRef.current = { key: sessionKey, gen: sessionRef.current.gen + 1 };
  }

  // Capture the trigger element and restore focus as soon as we exit.
  const rootRef = useRef<HTMLDivElement | null>(null);
  const returnFocusRef = useRef<HTMLElement | null>(null);
  const wasOpenRef = useRef(false);
  if (open && !wasOpenRef.current) {
    returnFocusRef.current =
      typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
  }
  wasOpenRef.current = open;

  const restoreFocus = (): void => {
    const previous = returnFocusRef.current;
    returnFocusRef.current = null;
    if (!previous || !previous.isConnected || typeof previous.focus !== 'function') return;
    const root = rootRef.current;
    const current = typeof document !== 'undefined' ? document.activeElement : null;
    const focusInside = Boolean(root && current && root.contains(current));
    const focusOnBody = !current || current === document.body || current === document.documentElement;
    if (!focusInside && !focusOnBody) return;
    try {
      previous.focus();
    } catch {
      // non-layout test environments may not implement focus cleanly
    }
  };

  useEffect(() => {
    if (!open || exiting) restoreFocus();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, exiting]);

  useEffect(
    () => () => {
      restoreFocus();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  );

  useTopLayerEscape(open && !exiting, onClose, () => composingRef.current);

  const showError = (message: string): void => {
    setError(message);
    setErrorNonce((value) => value + 1);
  };

  const closeOnBackdrop = (event: MouseEvent<HTMLDivElement>): void => {
    if (exiting) return;
    if (event.target === event.currentTarget) onClose();
  };

  const handleSubmit = async (event: FormEvent<HTMLFormElement>): Promise<void> => {
    event.preventDefault();
    if (submitting || !open || exiting) return;
    const capturedSession = sessionRef.current;
    const submitTaskId = task.id;
    setSubmitting(true);
    setError(null);
    const ok = await dismissTaskAsNoise(submitTaskId, {
      muteChat: muteChat && canMuteChat,
      noiseKeyword: noiseKeyword.trim() || undefined,
    });
    if (sessionRef.current !== capturedSession) return;
    setSubmitting(false);
    if (ok) onClose();
    else showError('标记失败，请稍后重试');
  };

  return (
    <div
      ref={rootRef}
      className="qq-dialog-backdrop"
      data-phase={phase}
      inert={exiting || undefined}
      aria-hidden={exiting || undefined}
      onTransitionEnd={onTransitionEnd}
      onMouseDown={closeOnBackdrop}
    >
      <form
        className="qq-dialog qq-dismiss-modal"
        role="dialog"
        aria-modal="true"
        aria-label="标记非待办"
        data-phase={phase}
        inert={exiting || undefined}
        aria-hidden={exiting || undefined}
        onTransitionEnd={onTransitionEnd}
        onSubmit={(event) => void handleSubmit(event)}
        onMouseDown={(event) => event.stopPropagation()}
      >
        <header className="qq-dialog__titlebar">
          <span className="qq-dialog__title-icon" aria-hidden="true">
            <Glyph name="todo" size={14} />
          </span>
          <span className="qq-dialog__title">标记为非待办</span>
          <button
            type="button"
            className="qq-dialog__close"
            aria-label="关闭非待办窗口"
            title="关闭 (Esc)"
            disabled={exiting}
            onClick={onClose}
          >
            <Glyph name="close" size={11} />
          </button>
        </header>

        <div className="qq-dialog__body qq-dismiss-modal__body">
          <div className="qq-dismiss-task">
            <p className="qq-dismiss-task__title" title={task.title}>
              {task.title}
            </p>
            <p className="qq-dismiss-task__meta">
              <Glyph name="wechat" size={12} />
              <span>来源会话：{chatName}</span>
            </p>
          </div>

          <label className={`qq-dismiss-check${canMuteChat ? '' : ' is-disabled'}`}>
            <input
              type="checkbox"
              checked={muteChat && canMuteChat}
              disabled={!canMuteChat || exiting}
              onChange={(event) => setMuteChat(event.target.checked)}
            />
            <span>同时屏蔽会话「{chatName}」</span>
          </label>

          <div className="qq-field">
            <label htmlFor="dismiss-noise-keyword">降噪关键词（可选）</label>
            <input
              id="dismiss-noise-keyword"
              className="qq-input"
              type="text"
              value={noiseKeyword}
              onChange={(event) => setNoiseKeyword(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === 'Enter' && (event.nativeEvent.isComposing || event.keyCode === 229 || composingRef.current)) {
                  event.preventDefault();
                }
              }}
              onCompositionStart={() => {
                composingRef.current = true;
              }}
              onCompositionEnd={() => {
                composingRef.current = false;
              }}
              placeholder="如：打卡 / 接龙"
              maxLength={30}
              autoComplete="off"
              spellCheck={false}
            />
          </div>

          {error ? (
            <p key={errorNonce} className="qq-form-error qq-shake-error" role="alert">
              {error}
            </p>
          ) : null}
        </div>

        <footer className="qq-dialog__foot">
          <span className="qq-dialog__foot-hint" />
          <div className="qq-dialog__actions">
            <button type="button" className="qq-btn qq-btn--sm" onClick={onClose} disabled={submitting || exiting}>
              取消
            </button>
            <button type="submit" className="qq-btn qq-btn--primary qq-btn--sm" disabled={submitting || exiting}>
              <Glyph name="check" size={12} />
              <span>{submitting ? '处理中…' : '确认非待办'}</span>
            </button>
          </div>
        </footer>
      </form>
    </div>
  );
}

export default DismissNoiseModal;
