import { useEffect, useMemo, useRef, useState, type FormEvent, type KeyboardEvent, type MouseEvent } from 'react';
import type { Task, TaskPriority } from '../../api/types';
import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';
import { computeSnoozeDeadline, type SnoozePreset } from '../../utils/tasks';

export interface TaskEditModalProps {
  task: Task;
  onClose: () => void;
}

const SNOOZE_BUTTONS: Array<{ preset: SnoozePreset; label: string; title: string }> = [
  { preset: 'tomorrow', label: '明天 18:00', title: '顺延到明天 18:00' },
  { preset: '3days', label: '+3 天', title: '顺延 3 天' },
  { preset: 'nextMonday', label: '下周一 10:00', title: '顺延到下周一 10:00' },
  { preset: 'clear', label: '清除截止', title: '清除截止时间' },
];

const PRIORITY_OPTIONS: Array<{ id: TaskPriority; label: string }> = [
  { id: 'high', label: '高优' },
  { id: 'normal', label: '普通' },
];

/** Retro QQ 2007 task edit dialog with quick snooze presets. */
export function TaskEditModal({ task, onClose }: TaskEditModalProps) {
  const updateTask = useAppStore((state) => state.updateTask);
  const pushToast = useAppStore((state) => state.pushToast);

  const [title, setTitle] = useState(task.title);
  const [detail, setDetail] = useState(task.detail);
  const [priority, setPriority] = useState<TaskPriority>(task.priority);
  const [deadlineRaw, setDeadlineRaw] = useState(task.deadlineRaw ?? '');
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const composingRef = useRef(false);
  const now = useMemo(() => new Date(), []);

  useEffect(() => {
    setTitle(task.title);
    setDetail(task.detail);
    setPriority(task.priority);
    setDeadlineRaw(task.deadlineRaw ?? '');
    setError(null);
    setSaving(false);
  }, [task.id, task.title, task.detail, task.priority, task.deadlineRaw]);

  useEffect(() => {
    const onKey = (event: globalThis.KeyboardEvent): void => {
      if (event.key !== 'Escape') return;
      // IME composition uses Esc to cancel candidates — never close the modal then.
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

  const applySnooze = (preset: SnoozePreset): void => {
    setDeadlineRaw(computeSnoozeDeadline(preset, now));
  };

  const handleSubmit = async (event: FormEvent<HTMLFormElement>): Promise<void> => {
    event.preventDefault();
    if (saving) return;
    const trimmed = title.trim();
    if (!trimmed) {
      setError('待办标题不能为空');
      return;
    }
    setSaving(true);
    setError(null);
    const ok = await updateTask(task.id, {
      title: trimmed,
      detail: detail.trim(),
      priority,
      deadline_raw: deadlineRaw.trim(),
    });
    setSaving(false);
    if (ok) {
      pushToast('info', '已保存待办修改');
      onClose();
    } else {
      setError('保存失败，请稍后重试');
    }
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>): void => {
    if (event.key === 'Enter' && (event.nativeEvent.isComposing || event.keyCode === 229 || composingRef.current)) {
      event.preventDefault();
    }
  };

  return (
    <div className="qq-dialog-backdrop" onMouseDown={closeOnBackdrop}>
      <form
        className="qq-dialog qq-edit-modal"
        role="dialog"
        aria-modal="true"
        aria-label="编辑待办"
        onSubmit={(event) => void handleSubmit(event)}
        onMouseDown={(event) => event.stopPropagation()}
        onKeyDown={handleKeyDown}
      >
        <header className="qq-dialog__titlebar">
          <span className="qq-dialog__title-icon" aria-hidden="true">
            <Glyph name="manual" size={14} />
          </span>
          <span className="qq-dialog__title">编辑待办</span>
          <span className="qq-dialog__sub" title={task.title}>
            {task.title}
          </span>
          <button type="button" className="qq-dialog__close" aria-label="关闭编辑窗口" title="关闭 (Esc)" onClick={onClose}>
            <Glyph name="close" size={11} />
          </button>
        </header>

        <div className="qq-dialog__body qq-edit-modal__body">
          <div className="qq-field">
            <label htmlFor="task-edit-title">标题</label>
            <input
              id="task-edit-title"
              className="qq-input"
              type="text"
              value={title}
              onChange={(event) => setTitle(event.target.value)}
              onCompositionStart={() => {
                composingRef.current = true;
              }}
              onCompositionEnd={() => {
                composingRef.current = false;
              }}
              placeholder="待办标题"
              maxLength={200}
              autoComplete="off"
              spellCheck={false}
              autoFocus
            />
          </div>

          <div className="qq-field">
            <label htmlFor="task-edit-detail">补充说明</label>
            <textarea
              id="task-edit-detail"
              className="qq-input qq-textarea"
              rows={3}
              value={detail}
              onChange={(event) => setDetail(event.target.value)}
              onCompositionStart={() => {
                composingRef.current = true;
              }}
              onCompositionEnd={() => {
                composingRef.current = false;
              }}
              placeholder="补充背景、链接或验收说明（可选）"
              maxLength={1000}
              spellCheck={false}
            />
          </div>

          <div className="qq-field">
            <span className="qq-field__label">优先级</span>
            <div className="qq-seg qq-seg--priority" role="radiogroup" aria-label="优先级">
              {PRIORITY_OPTIONS.map((option) => {
                const active = priority === option.id;
                return (
                  <button
                    key={option.id}
                    type="button"
                    role="radio"
                    aria-checked={active}
                    className={`qq-seg__btn${active ? ' is-active' : ''}`}
                    onClick={() => setPriority(option.id)}
                  >
                    {option.label}
                  </button>
                );
              })}
            </div>
          </div>

          <div className="qq-field">
            <label htmlFor="task-edit-deadline">截止时间</label>
            <input
              id="task-edit-deadline"
              className="qq-input"
              type="text"
              value={deadlineRaw}
              onChange={(event) => setDeadlineRaw(event.target.value)}
              onCompositionStart={() => {
                composingRef.current = true;
              }}
              onCompositionEnd={() => {
                composingRef.current = false;
              }}
              placeholder="如 明天 18:00 / 2026-12-25 18:00；留空清除"
              maxLength={60}
              autoComplete="off"
              spellCheck={false}
            />
            <div className="qq-snooze-row" role="group" aria-label="快捷顺延">
              {SNOOZE_BUTTONS.map((item) => (
                <button
                  key={item.preset}
                  type="button"
                  className={`qq-snooze-btn${item.preset === 'clear' ? ' qq-snooze-btn--clear' : ''}`}
                  title={item.title}
                  onClick={() => applySnooze(item.preset)}
                >
                  {item.label}
                </button>
              ))}
            </div>
            <p className="qq-form-hint">支持自然语言或 YYYY-MM-DD HH:mm；留空保存表示清除截止时间。</p>
          </div>
        </div>

        <footer className="qq-dialog__foot">
          {error ? (
            <p className="qq-form-error" role="alert">
              {error}
            </p>
          ) : (
            <span className="qq-dialog__foot-hint">
              <Glyph name="shield" size={11} />
              仅修改本地待办，不会向微信发送任何消息
            </span>
          )}
          <div className="qq-dialog__actions">
            <button type="button" className="qq-btn qq-btn--sm" onClick={onClose} disabled={saving}>
              取消
            </button>
            <button type="submit" className="qq-btn qq-btn--primary qq-btn--sm" disabled={saving}>
              <Glyph name="check" size={12} />
              <span>{saving ? '保存中…' : '保存修改'}</span>
            </button>
          </div>
        </footer>
      </form>
    </div>
  );
}

export default TaskEditModal;
