import { useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from 'react';
import type { TaskPriority } from '../../api/types';
import { Collapsible } from '../../motion';
import { Glyph } from '../../themes/qq-2007/icons';

export interface QuickAddInput {
  title: string;
  detail?: string;
  priority?: TaskPriority;
  deadlineRaw?: string;
}

export interface QuickAddComposerProps {
  creating: boolean;
  focusSignal: number;
  onCreate: (input: QuickAddInput) => Promise<boolean>;
}

const PRIORITIES: Array<{ id: TaskPriority; label: string }> = [
  { id: 'normal', label: '普通' },
  { id: 'high', label: '高优' },
  { id: 'low', label: '低优' },
];

/** QQ 2007 chat-composer style quick-add box with priority, deadline & glossy 添加(S) button. */
export function QuickAddComposer({ creating, focusSignal, onCreate }: QuickAddComposerProps) {
  const [title, setTitle] = useState('');
  const [detail, setDetail] = useState('');
  const [priority, setPriority] = useState<TaskPriority>('normal');
  const [deadlineRaw, setDeadlineRaw] = useState('');
  const [showDetail, setShowDetail] = useState(false);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);
  const lastFocusSignal = useRef(focusSignal);

  useEffect(() => {
    if (focusSignal !== lastFocusSignal.current) {
      lastFocusSignal.current = focusSignal;
      inputRef.current?.focus();
      inputRef.current?.scrollIntoView({ block: 'nearest' });
    }
  }, [focusSignal]);

  const submit = async (): Promise<void> => {
    const trimmed = title.trim();
    if (!trimmed || creating) return;
    const ok = await onCreate({
      title: trimmed,
      detail: detail.trim() || undefined,
      priority,
      deadlineRaw: deadlineRaw.trim() || undefined,
    });
    if (ok) {
      setTitle('');
      setDetail('');
      setDeadlineRaw('');
      setPriority('normal');
      setShowDetail(false);
      inputRef.current?.focus();
    }
  };

  const handleSubmit = (event: FormEvent<HTMLFormElement>): void => {
    event.preventDefault();
    void submit();
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>): void => {
    if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
      event.preventDefault();
      void submit();
    }
  };

  return (
    <form className="qq-composer" onSubmit={handleSubmit} aria-label="快速添加待办">
      <div className="qq-composer__toolbar">
        <div className="qq-composer__group" role="group" aria-label="优先级">
          <span className="qq-composer__tool-label">优先级</span>
          {PRIORITIES.map((item) => (
            <button
              key={item.id}
              type="button"
              className={`qq-prio-chip qq-prio-chip--${item.id}${priority === item.id ? ' is-active' : ''}`}
              aria-pressed={priority === item.id}
              onClick={() => setPriority(item.id)}
            >
              {item.label}
            </button>
          ))}
        </div>
        <label className="qq-composer__deadline">
          <Glyph name="calendar" size={13} />
          <input
            type="text"
            value={deadlineRaw}
            onChange={(event) => setDeadlineRaw(event.target.value)}
            placeholder="截止：如 明天 18:00 / 本周五 15:00"
            aria-label="截止时间（自然语言）"
            maxLength={60}
            spellCheck={false}
          />
        </label>
        <button
          type="button"
          className={`qq-composer__note-toggle${showDetail ? ' is-active' : ''}`}
          aria-pressed={showDetail}
          onClick={() => setShowDetail((value) => !value)}
          title="添加备注说明"
        >
          <Glyph name="manual" size={13} />
          <span>备注</span>
        </button>
      </div>

      <div className="qq-composer__paper">
        <textarea
          ref={inputRef}
          className="qq-composer__input"
          value={title}
          onChange={(event) => setTitle(event.target.value)}
          onKeyDown={handleKeyDown}
          placeholder="输入待办内容，例如：周五 18:00 前把周报发到项目群…（⌘/Ctrl + Enter 快速添加）"
          rows={1}
          maxLength={200}
          aria-label="待办内容"
        />
        <Collapsible open={showDetail}>
          <input
            type="text"
            className="qq-composer__detail"
            style={{ width: '100%' }}
            value={detail}
            onChange={(event) => setDetail(event.target.value)}
            placeholder="补充备注（可选）"
            aria-label="补充备注"
            maxLength={300}
          />
        </Collapsible>
      </div>

      <div className="qq-composer__footer">
        <span className="qq-composer__hint" />
        <div className="qq-composer__footer-right">
          <span className={`qq-composer__count${title.length > 180 ? ' is-warn' : ''}`}>{title.trim().length}/200</span>
          <button type="submit" className="qq-btn qq-btn--primary qq-composer__submit" disabled={creating || !title.trim()}>
            {creating ? '添加中…' : '添加(S)'}
          </button>
        </div>
      </div>
    </form>
  );
}
