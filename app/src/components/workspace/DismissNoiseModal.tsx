import { useEffect, useRef, useState, type FormEvent, type MouseEvent } from 'react';
import type { Task } from '../../api/types';
import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';

export interface DismissNoiseModalProps {
  task: Task;
  onClose: () => void;
}

/** Small Retro QQ dialog for marking a false-positive WeChat task as noise. */
export function DismissNoiseModal({ task, onClose }: DismissNoiseModalProps) {
  const dismissTaskAsNoise = useAppStore((state) => state.dismissTaskAsNoise);
  const [muteChat, setMuteChat] = useState(false);
  const [noiseKeyword, setNoiseKeyword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const composingRef = useRef(false);

  const chatName = task.chatName?.trim() || '未知群聊';

  useEffect(() => {
    const onKey = (event: globalThis.KeyboardEvent): void => {
      if (event.key !== 'Escape') return;
      if (event.isComposing || event.keyCode === 229 || composingRef.current) return;
      event.preventDefault();
      onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  const closeOnBackdrop = (event: MouseEvent<HTMLDivElement>): void => {
    if (event.target === event.currentTarget) onClose();
  };

  const handleSubmit = async (event: FormEvent<HTMLFormElement>): Promise<void> => {
    event.preventDefault();
    if (submitting) return;
    setSubmitting(true);
    setError(null);
    const ok = await dismissTaskAsNoise(task.id, {
      muteChat: muteChat && Boolean(task.chatName),
      noiseKeyword: noiseKeyword.trim() || undefined,
    });
    setSubmitting(false);
    if (ok) onClose();
    else setError('标记失败，请稍后重试');
  };

  return (
    <div className="qq-dialog-backdrop" onMouseDown={closeOnBackdrop}>
      <form
        className="qq-dialog qq-dismiss-modal"
        role="dialog"
        aria-modal="true"
        aria-label="标记非待办"
        onSubmit={(event) => void handleSubmit(event)}
        onMouseDown={(event) => event.stopPropagation()}
      >
        <header className="qq-dialog__titlebar">
          <span className="qq-dialog__title-icon" aria-hidden="true">
            <Glyph name="shield" size={14} />
          </span>
          <span className="qq-dialog__title">标记为非待办</span>
          <button type="button" className="qq-dialog__close" aria-label="关闭非待办窗口" title="关闭 (Esc)" onClick={onClose}>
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

          <p className="qq-form-hint">
            这条待办会被移出清单；可选同时屏蔽该会话或添加降噪关键词，让 AI 以后少提这类消息。
          </p>

          <label className={`qq-dismiss-check${task.chatName ? '' : ' is-disabled'}`}>
            <input
              type="checkbox"
              checked={muteChat && Boolean(task.chatName)}
              disabled={!task.chatName}
              onChange={(event) => setMuteChat(event.target.checked)}
            />
            <span>同时屏蔽会话「{chatName}」（不再自动提取）</span>
          </label>

          <div className="qq-field">
            <label htmlFor="dismiss-noise-keyword">添加降噪关键词（可选，如：打卡 / 接龙）</label>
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
            <p className="qq-form-error" role="alert">
              {error}
            </p>
          ) : null}
        </div>

        <footer className="qq-dialog__foot">
          <span className="qq-dialog__foot-hint">
            <Glyph name="shield" size={11} />
            只读规则仅作用于本地提取，不会改动微信数据
          </span>
          <div className="qq-dialog__actions">
            <button type="button" className="qq-btn qq-btn--sm" onClick={onClose} disabled={submitting}>
              取消
            </button>
            <button type="submit" className="qq-btn qq-btn--primary qq-btn--sm" disabled={submitting}>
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
