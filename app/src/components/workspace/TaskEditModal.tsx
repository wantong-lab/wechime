import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type MouseEvent,
  type TransitionEvent,
} from 'react';
import type { Task, TaskPriority } from '../../api/types';
import { useTopLayerEscape, type PresencePhase } from '../../motion';
import { useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';
import { computeSnoozeDeadline, type SnoozePreset } from '../../utils/tasks';

export interface TaskEditModalProps {
  task: Task;
  onClose: () => void;
  /** True while open; false during the presence exit phase. Defaults to `!exiting`. */
  open?: boolean;
  phase?: PresencePhase;
  exiting?: boolean;
  onTransitionEnd?: (event: TransitionEvent<HTMLElement>) => void;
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
  { id: 'low', label: '低优' },
];

/** Retro QQ 2007 task edit dialog with quick snooze presets. */
export function TaskEditModal({
  task,
  onClose,
  open: openProp,
  phase,
  exiting: exitingProp,
  onTransitionEnd,
}: TaskEditModalProps) {
  const updateTask = useAppStore((state) => state.updateTask);
  const pushToast = useAppStore((state) => state.pushToast);

  const exiting = exitingProp ?? phase === 'exiting';
  const open = openProp ?? !exiting;

  const [title, setTitle] = useState(task.title);
  const [detail, setDetail] = useState(task.detail);
  const [priority, setPriority] = useState<TaskPriority>(task.priority);
  const [deadlineRaw, setDeadlineRaw] = useState(task.deadlineRaw ?? '');
  const [error, setError] = useState<string | null>(null);
  const [errorNonce, setErrorNonce] = useState(0);
  const [saving, setSaving] = useState(false);
  const composingRef = useRef(false);
  const now = useMemo(() => new Date(), []);

  // Reset the form whenever the target task changes or the dialog (re)opens.
  const [formTaskId, setFormTaskId] = useState(task.id);
  const [formOpen, setFormOpen] = useState(open);
  if (formTaskId !== task.id || formOpen !== open) {
    setFormTaskId(task.id);
    setFormOpen(open);
    if (open) {
      setTitle(task.title);
      setDetail(task.detail);
      setPriority(task.priority);
      setDeadlineRaw(task.deadlineRaw ?? '');
      setError(null);
      setSaving(false);
    }
  }

  // Session generation guard: a slow save for task A must never close task B
  // or apply task A's completion/error state onto task B's form.
  const sessionKey = `${task.id}:${open ? 'open' : 'closed'}`;
  const sessionRef = useRef({ key: sessionKey, gen: 0 });
  if (sessionRef.current.key !== sessionKey) {
    sessionRef.current = { key: sessionKey, gen: sessionRef.current.gen + 1 };
  }

  // Capture the element that opened us, then restore focus as soon as we exit.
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

  const applySnooze = (preset: SnoozePreset): void => {
    setDeadlineRaw(computeSnoozeDeadline(preset, now));
  };

  const handleSubmit = async (event: FormEvent<HTMLFormElement>): Promise<void> => {
    event.preventDefault();
    if (saving || !open || exiting) return;
    const trimmed = title.trim();
    if (!trimmed) {
      showError('待办标题不能为空');
      return;
    }
    const capturedSession = sessionRef.current;
    const submitTaskId = task.id;
    setSaving(true);
    setError(null);
    const ok = await updateTask(submitTaskId, {
      title: trimmed,
      detail: detail.trim(),
      priority,
      deadline_raw: deadlineRaw.trim(),
    });
    if (sessionRef.current !== capturedSession) return;
    setSaving(false);
    if (ok) {
      pushToast('info', '已保存待办修改');
      onClose();
    } else {
      showError('保存失败，请稍后重试');
    }
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>): void => {
    if (event.key === 'Enter' && (event.nativeEvent.isComposing || event.keyCode === 229 || composingRef.current)) {
      event.preventDefault();
    }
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
        className="qq-dialog qq-edit-modal"
        role="dialog"
        aria-modal="true"
        aria-label="编辑待办"
        data-phase={phase}
        inert={exiting || undefined}
        aria-hidden={exiting || undefined}
        onTransitionEnd={onTransitionEnd}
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
          <button
            type="button"
            className="qq-dialog__close"
            aria-label="关闭编辑窗口"
            title="关闭 (Esc)"
            disabled={exiting}
            onClick={onClose}
          >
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
          </div>
        </div>

        <footer className="qq-dialog__foot">
          {error ? (
            <p key={errorNonce} className="qq-form-error qq-shake-error" role="alert">
              {error}
            </p>
          ) : (
            <span className="qq-dialog__foot-hint" />
          )}
          <div className="qq-dialog__actions">
            <button type="button" className="qq-btn qq-btn--sm" onClick={onClose} disabled={saving || exiting}>
              取消
            </button>
            <button type="submit" className="qq-btn qq-btn--primary qq-btn--sm" disabled={saving || exiting}>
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
