import type { MouseEvent as ReactMouseEvent } from 'react';
import type { Task } from '../../api/types';
import { formatDateTime, formatDeadline, formatDeadlineRelative, formatLeadDays } from '../../utils/format';
import { resolveUrgency } from '../../utils/tasks';
import { Glyph } from '../../themes/qq-2007/icons';

export interface TaskCardProps {
  task: Task;
  now: Date;
  busy: boolean;
  onToggle: (id: string) => void;
  onDelete: (id: string) => void;
  onViewContext: (task: Task) => void;
  onEdit?: (task: Task) => void;
  onQuickSnooze?: (task: Task) => void;
  onDismissNoise?: (task: Task) => void;
  batchMode?: boolean;
  selected?: boolean;
  onSelectChange?: (id: string, selected: boolean) => void;
}

const PRIORITY_LABEL: Record<string, string> = { high: '高优', normal: '普通', low: '低优' };

/** QQ 2007 workspace task card: paper-white face, urgency sticky-note variants. */
export function TaskCard({
  task,
  now,
  busy,
  onToggle,
  onDelete,
  onViewContext,
  onEdit,
  onQuickSnooze,
  onDismissNoise,
  batchMode = false,
  selected = false,
  onSelectChange,
}: TaskCardProps) {
  const done = task.status === 'done';
  const active = task.status === 'todo';
  const urgency = resolveUrgency(task, now);
  const overdue = !done && urgency === 'expired';
  const advance = !done && urgency === 'advance_pin';
  const hasDeadline = Boolean(task.deadline);
  const deadlineText = hasDeadline ? formatDeadline(task.deadline, now) : task.deadlineRaw ?? '';
  const relative = hasDeadline ? formatDeadlineRelative(task.deadline, now) : '';
  const classes = [
    'qq-task-card',
    `qq-task-card--${task.priority}`,
    done ? 'is-done' : '',
    overdue ? 'is-expired' : '',
    advance ? 'is-advance' : '',
    batchMode ? 'is-batch' : '',
    selected ? 'is-selected' : '',
  ]
    .filter(Boolean)
    .join(' ');
  const sourceLabel = task.platform === 'wechat' ? `微信${task.chatName ? ` · ${task.chatName}` : ''}` : '手动';
  const leadLabel = task.leadDays > 0 ? formatLeadDays(task.leadDays) : '';

  const handleCardDoubleClick = (event: ReactMouseEvent<HTMLElement>): void => {
    const target = event.target as HTMLElement | null;
    if (target && typeof target.closest === 'function' && target.closest('button, input, textarea, select, a')) return;
    onEdit?.(task);
  };

  return (
    <article
      className={classes}
      data-task-id={task.id}
      data-urgency={done ? 'done' : urgency}
      data-platform={task.platform}
      data-selected={selected ? 'true' : 'false'}
      aria-busy={busy}
      onDoubleClick={handleCardDoubleClick}
    >
      {batchMode ? (
        <button
          type="button"
          className={`qq-select-check${selected ? ' is-checked' : ''}`}
          role="checkbox"
          aria-checked={selected}
          aria-label={`选择待办：${task.title}`}
          onClick={() => onSelectChange?.(task.id, !selected)}
        >
          {selected ? <Glyph name="check" size={10} /> : null}
        </button>
      ) : null}

      <button
        type="button"
        className={`qq-check${done ? ' is-checked' : ''}`}
        role="checkbox"
        aria-checked={done}
        aria-label={done ? `恢复待办：${task.title}` : `完成待办：${task.title}`}
        disabled={busy}
        onClick={() => onToggle(task.id)}
      >
        {done ? <Glyph name="check" size={11} /> : null}
      </button>

      <div className="qq-task-card__body">
        <div className="qq-task-card__top">
          <h3 className="qq-task-card__title" title={`${task.title}（双击编辑）`}>
            {task.title}
          </h3>
          <div className="qq-task-card__side">
            {active && onQuickSnooze ? (
              <button
                type="button"
                className="qq-card-quick-snooze"
                title="顺延到明天 18:00"
                disabled={busy}
                onClick={() => onQuickSnooze(task)}
              >
                <Glyph name="advance" size={11} />
                <span>顺延</span>
              </button>
            ) : null}
            <span className={`qq-prio qq-prio--${task.priority}`}>{PRIORITY_LABEL[task.priority] ?? '普通'}</span>
            <button
              type="button"
              className="qq-task-card__del"
              title="删除这条待办"
              aria-label={`删除待办：${task.title}`}
              disabled={busy}
              onClick={() => onDelete(task.id)}
            >
              <Glyph name="trash" size={14} />
            </button>
          </div>
        </div>

        {task.detail ? (
          <p className="qq-task-card__detail" title={task.detail}>
            {task.detail}
          </p>
        ) : null}

        <div className="qq-task-card__meta">
          <span
            className={`qq-source qq-source--${task.platform}`}
            title={task.platform === 'wechat' ? `来源微信群：${task.chatName ?? '未知群聊'}` : '手动创建'}
          >
            <Glyph name={task.platform === 'wechat' ? 'wechat' : 'manual'} size={12} />
            <span className="qq-source__text">{sourceLabel}</span>
          </span>

          {task.platform === 'wechat' && task.senderName ? (
            <span className="qq-meta-chip qq-meta-chip--sender" title={`消息发送者：${task.senderName}`}>
              {task.senderName}
            </span>
          ) : null}

          {task.platform === 'wechat' ? (
            <button
              type="button"
              className="qq-context-btn"
              title={`查看这条待办对应的微信原话（只读）：${task.title}`}
              onClick={() => onViewContext(task)}
            >
              <Glyph name="chat" size={11} />
              <span>查看原话</span>
            </button>
          ) : null}

          {onEdit ? (
            <button
              type="button"
              className="qq-card-action"
              title={`编辑待办：${task.title}`}
              disabled={busy}
              onClick={() => onEdit(task)}
            >
              <Glyph name="new" size={11} />
              <span>编辑</span>
            </button>
          ) : null}

          {active && task.platform === 'wechat' && onDismissNoise ? (
            <button
              type="button"
              className="qq-card-action qq-card-action--noise"
              title="误报？标记为非待办，并可屏蔽会话或添加降噪关键词"
              disabled={busy}
              onClick={() => onDismissNoise(task)}
            >
              <Glyph name="close" size={10} />
              <span>非待办</span>
            </button>
          ) : null}

          {deadlineText ? (
            <span
              className={`qq-deadline${overdue ? ' is-expired' : advance ? ' is-advance' : ''}`}
              title={
                hasDeadline
                  ? `截止 ${formatDateTime(task.deadline)}${task.deadlineRaw ? ` · 原文「${task.deadlineRaw}」` : ''}`
                  : `自然语言截止：${task.deadlineRaw}`
              }
            >
              <Glyph name="clock" size={12} />
              <span>{deadlineText}</span>
              {!done && relative ? <em className="qq-deadline__rel">{relative}</em> : null}
            </span>
          ) : (
            <span className="qq-deadline qq-deadline--none">无截止时间</span>
          )}

          {leadLabel && !done ? (
            <span
              className={`qq-lead${advance ? ' is-active' : ''}`}
              title={task.leadDeadline ? `提前提醒开始于 ${formatDateTime(task.leadDeadline)}` : '提前提醒'}
            >
              <Glyph name="advance" size={12} />
              <span>{advance ? `提前提醒中 · ${leadLabel}` : leadLabel}</span>
            </span>
          ) : null}

          {done && task.completedAt ? (
            <span className="qq-meta-chip qq-meta-chip--done">
              <Glyph name="check" size={10} />
              完成于 {formatDateTime(task.completedAt)}
            </span>
          ) : null}
        </div>
      </div>
    </article>
  );
}

