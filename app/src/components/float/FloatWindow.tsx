import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { useFlipList, usePresence, useSlidingIndicator, useTopLayerEscape } from '../../motion';
import type { TaskPriority } from '../../api/types';
import { useAppStore } from '../../stores/appStore';
import { useThemeSlots } from '../../themes/ThemeContext';
import { Glyph, Mascot } from '../../themes/qq-2007/icons';
import { isEditableTarget } from '../../utils/clipboard';
import { formatDeadline, formatClock, formatRelativeTime } from '../../utils/format';
import { completionPercent, computeStats, countUrgent, filterAndSortTasks, pickNextUrgentTask, resolveUrgency, type TaskFilter } from '../../utils/tasks';
import { useClock } from '../common/useClock';
import { ToastStack } from '../common/ToastStack';
import { UndoBar } from '../common/UndoBar';
import { TaskContextModal } from '../context/TaskContextModal';

type FloatChip = 'all' | 'todo' | 'high' | 'wechat' | 'manual' | 'done';

const FLOAT_CHIPS: Array<{ id: FloatChip; label: string }> = [
  { id: 'all', label: '全部' },
  { id: 'todo', label: '待办' },
  { id: 'high', label: '高优' },
  { id: 'wechat', label: '微信' },
  { id: 'manual', label: '手动' },
  { id: 'done', label: '已完成' },
];

const PRIORITY_OPTIONS: Array<{ id: TaskPriority; label: string }> = [
  { id: 'normal', label: '普通' },
  { id: 'high', label: '高优' },
  { id: 'low', label: '低优' },
];

function chipToFilterParts(chip: FloatChip): Pick<TaskFilter, 'quickView' | 'platform'> {
  switch (chip) {
    case 'todo':
      return { quickView: 'todo', platform: 'all' };
    case 'high':
      return { quickView: 'high', platform: 'all' };
    case 'done':
      return { quickView: 'done', platform: 'all' };
    case 'wechat':
      return { quickView: 'all', platform: 'wechat' };
    case 'manual':
      return { quickView: 'all', platform: 'manual' };
    default:
      return { quickView: 'all', platform: 'all' };
  }
}

/** 380×600 always-on-top QQ 2007 friend-list floating panel. */
export function FloatWindow() {
  const slots = useThemeSlots();
  const now = useClock(15_000);

  const tasks = useAppStore((state) => state.tasks);
  const connected = useAppStore((state) => state.connected);
  const mode = useAppStore((state) => state.providerMode);
  const syncing = useAppStore((state) => state.syncing);
  const updatingIds = useAppStore((state) => state.updatingIds);
  const floatPinned = useAppStore((state) => state.floatPinned);
  const floatOpacity = useAppStore((state) => state.floatOpacity);
  const floatZoom = useAppStore((state) => state.floatZoom);
  const lastSyncSummary = useAppStore((state) => state.lastSyncSummary);
  const health = useAppStore((state) => state.health);

  const setFloatPinned = useAppStore((state) => state.setFloatPinned);
  const setFloatOpacity = useAppStore((state) => state.setFloatOpacity);
  const setFloatZoom = useAppStore((state) => state.setFloatZoom);
  const createTask = useAppStore((state) => state.createTask);
  const toggleTaskStatus = useAppStore((state) => state.toggleTaskStatus);
  const deleteTask = useAppStore((state) => state.deleteTask);
  const openTaskContext = useAppStore((state) => state.openTaskContext);
  const runSync = useAppStore((state) => state.runSync);
  const openMain = useAppStore((state) => state.openMain);
  const windowHide = useAppStore((state) => state.windowHide);
  const windowShow = useAppStore((state) => state.windowShow);
  const windowCloseOrHide = useAppStore((state) => state.windowCloseOrHide);

  const [chip, setChip] = useState<FloatChip>('all');
  const [search, setSearch] = useState('');
  const [prefsOpen, setPrefsOpen] = useState(false);
  const [scrubbing, setScrubbing] = useState(false);
  const [title, setTitle] = useState('');
  const [deadlineRaw, setDeadlineRaw] = useState('');
  const [priority, setPriority] = useState<TaskPriority>('normal');
  const [adding, setAdding] = useState(false);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const chipsRef = useRef<HTMLDivElement | null>(null);
  const listRef = useRef<HTMLUListElement | null>(null);

  const prefsPresence = usePresence(prefsOpen, { exitMs: 130 });
  useTopLayerEscape(prefsOpen, () => setPrefsOpen(false));
  const chipIndicator = useSlidingIndicator<HTMLSpanElement>(chipsRef, chip, {
    activeSelector: '.qq-fb-chip.is-active',
  });

  useEffect(() => {
    const onGlobalKey = (event: KeyboardEvent): void => {
      const undoCombo = (event.metaKey || event.ctrlKey) && !event.shiftKey && event.key.toLowerCase() === 'z';
      if (!undoCombo) return;
      // IME composition uses Ctrl/Cmd+Z internally — never hijack it.
      if (event.isComposing || event.keyCode === 229) return;
      if (isEditableTarget(event.target)) return;
      const state = useAppStore.getState();
      if (!state.undoEntry) return;
      event.preventDefault();
      void state.undoLast();
    };
    window.addEventListener('keydown', onGlobalKey);
    return () => window.removeEventListener('keydown', onGlobalKey);
  }, []);

  const stats = useMemo(() => computeStats(tasks), [tasks]);
  const urgent = useMemo(() => countUrgent(tasks, now), [tasks, now]);
  const completion = completionPercent(stats);
  const filter: TaskFilter = useMemo(
    () => ({ ...chipToFilterParts(chip), chat: null, q: search }),
    [chip, search],
  );
  const visible = useMemo(() => filterAndSortTasks(tasks, filter, 'smart', now), [tasks, filter, now]);
  const flipKeys = useMemo(() => visible.map((task) => task.id).join('|'), [visible]);
  useFlipList(listRef, flipKeys);

  useEffect(() => {
    if (!scrubbing) return;
    const stop = (): void => setScrubbing(false);
    window.addEventListener('pointerup', stop);
    window.addEventListener('pointercancel', stop);
    window.addEventListener('blur', stop);
    return () => {
      window.removeEventListener('pointerup', stop);
      window.removeEventListener('pointercancel', stop);
      window.removeEventListener('blur', stop);
    };
  }, [scrubbing]);

  const bubbleText = useMemo(() => {
    if (mode === 'live' && !connected) return '核心服务未连接，连接恢复后小蓝会立刻继续同步待办～';
    if (syncing) return '正在扫描微信群消息，抓取新的 DDL 中…';
    const next = pickNextUrgentTask(tasks, now);
    if (!next) return tasks.length === 0 ? '还没有待办，点下方输入框快速添加一条吧！' : '全部搞定！小蓝继续替你盯着群消息～';
    if (urgent.expired > 0) return `有 ${urgent.expired} 件已过期，先处理「${next.title}」吧！`;
    const deadlinePart = next.deadline ? `（${formatDeadline(next.deadline, now)}）` : '';
    return `还有 ${stats.todo} 件待办，最近：${next.title}${deadlinePart}`;
  }, [mode, connected, syncing, tasks, now, urgent.expired, stats.todo]);

  const syncText = syncing
    ? '正在同步…'
    : lastSyncSummary
      ? `上次同步 ${formatRelativeTime(lastSyncSummary.at, now)}`
      : health?.lastSync
        ? `上次同步 ${formatRelativeTime(health.lastSync, now)}`
        : '尚未同步';

  const handleAdd = async (event: FormEvent<HTMLFormElement>): Promise<void> => {
    event.preventDefault();
    const trimmed = title.trim();
    if (!trimmed || adding) return;
    setAdding(true);
    const ok = await createTask({ title: trimmed, priority, deadlineRaw: deadlineRaw.trim() || undefined });
    setAdding(false);
    if (ok) {
      setTitle('');
      setDeadlineRaw('');
      setPriority('normal');
      inputRef.current?.focus();
    }
  };

  const handleOpenMain = async (): Promise<void> => {
    await openMain();
    await windowHide('float');
  };

  const handleCollapseToPill = async (): Promise<void> => {
    await windowHide('float');
    await windowShow('pill');
  };

  const chipCount = (id: FloatChip): number => {
    switch (id) {
      case 'todo':
        return stats.todo;
      case 'high':
        return stats.high;
      case 'done':
        return stats.done;
      case 'wechat':
        return tasks.filter((task) => task.platform === 'wechat').length;
      case 'manual':
        return tasks.filter((task) => task.platform === 'manual').length;
      default:
        return tasks.length;
    }
  };

  return (
    <slots.FloatChrome opacity={floatOpacity} zoom={floatZoom}>
      <div className={`qq-float-content${scrubbing ? ' qq-is-scrubbing' : ''}`} data-window="float">
        <slots.TitleBar
          variant="float"
          title="待办小蓝"
          windowLabel="float"
          pinned={floatPinned}
          onMinimize={() => undefined}
          onToggleMaximize={() => undefined}
          onClose={() => void windowCloseOrHide('float')}
          onTogglePin={() => void setFloatPinned(!floatPinned)}
          onOpenMain={() => void handleOpenMain()}
          onCollapse={() => void handleCollapseToPill()}
        />

        <div className="qq-fb-top">
          <div className="qq-fb-intro">
            <span className="qq-fb-intro__avatar" aria-hidden="true">
              <Mascot size={52} mood={syncing ? 'working' : 'happy'} />
            </span>
            <div className="qq-fb-intro__text">
              <div className="qq-fb-intro__line">
                <strong>待办小蓝</strong>
                <span className="qq-fb-intro__lv">LV 07</span>
                {mode === 'mock' ? <span className="qq-fb-intro__mock">MOCK</span> : null}
                <span className={`qq-presence-dot ${mode === 'mock' ? 'is-mock' : connected ? 'is-online' : 'is-offline'}`} />
              </div>
              <p className="qq-fb-intro__bubble" title={bubbleText}>
                {bubbleText}
              </p>
              <div className="qq-fb-intro__stats">
                <span>待办 <strong>{stats.todo}</strong></span>
                <span>高优 <strong>{stats.high}</strong></span>
                <span>完成 <strong>{completion}%</strong></span>
                {urgent.expired > 0 ? <span className="is-expired">过期 {urgent.expired}</span> : null}
                {urgent.advance > 0 ? <span className="is-advance">提醒 {urgent.advance}</span> : null}
              </div>
            </div>
          </div>

          <div className="qq-fb-search">
            <label className="qq-search qq-search--float">
              <Glyph name="search" size={13} className="qq-search__icon" />
              <input
                type="search"
                className="qq-search__input"
                value={search}
                onChange={(event) => setSearch(event.target.value)}
                placeholder="搜索群名 / 待办…"
                aria-label="搜索待办"
                spellCheck={false}
              />
            </label>
            <button
              type="button"
              className={`qq-icon-btn${prefsOpen ? ' is-active' : ''}`}
              title="浮窗设置（置顶 / 透明度 / 缩放）"
              aria-label="浮窗设置"
              aria-expanded={prefsOpen}
              onClick={() => setPrefsOpen((value) => !value)}
            >
              <Glyph name="settings" size={16} />
            </button>
          </div>

          <div className="qq-fb-chips" role="tablist" aria-label="筛选待办" ref={chipsRef} style={{ position: 'relative' }}>
            {FLOAT_CHIPS.map((item) => (
              <button
                key={item.id}
                type="button"
                role="tab"
                aria-selected={chip === item.id}
                className={`qq-fb-chip${chip === item.id ? ' is-active' : ''}`}
                onClick={() => setChip(item.id)}
                data-chip={item.id}
              >
                {item.label}
                <span className="qq-fb-chip__count">{chipCount(item.id)}</span>
              </button>
            ))}
            <span
              ref={chipIndicator.indicatorRef}
              className="qq-slide-indicator"
              data-ready={chipIndicator.ready ? 'true' : 'false'}
              style={chipIndicator.style}
              aria-hidden="true"
            />
          </div>
        </div>

        <div className="qq-fb-list-wrap">
          {visible.length === 0 ? (
            <div className="qq-fb-empty">
              <Mascot size={84} mood="sleepy" />
              <p>{chip === 'all' && !search ? '还没有待办，快速添加一条吧！' : '这个筛选下没有待办'}</p>
            </div>
          ) : (
            <ul ref={listRef} className="qq-fb-list" aria-label="待办列表">
              {visible.map((task) => {
                const done = task.status === 'done';
                const urgency = resolveUrgency(task, now);
                const busy = Boolean(updatingIds[task.id]);
                const urgencyClass = done ? 'is-done' : urgency === 'expired' ? 'is-expired' : urgency === 'advance_pin' ? 'is-advance' : '';
                const deadlineLabel = task.deadline ? formatDeadline(task.deadline, now) : task.deadlineRaw ?? '';
                return (
                  <li
                    key={task.id}
                    className={`qq-fb-task ${urgencyClass}`}
                    data-flip-key={task.id}
                    data-task-id={task.id}
                    data-urgency={done ? 'done' : urgency}
                    data-priority={task.priority}
                  >
                    <button
                      type="button"
                      className={`qq-check qq-check--sm${done ? ' is-checked' : ''}`}
                      role="checkbox"
                      aria-checked={done}
                      aria-label={done ? `恢复待办：${task.title}` : `完成待办：${task.title}`}
                      disabled={busy}
                      onClick={() => void toggleTaskStatus(task.id)}
                    >
                      {done ? <Glyph name="check" size={9} /> : null}
                    </button>
                    <div className="qq-fb-task__body">
                      <span className="qq-fb-task__title" title={task.title}>
                        {task.title}
                      </span>
                      <span className="qq-fb-task__meta">
                        <span className={`qq-fb-tag qq-fb-tag--${task.platform}`}>
                          {task.platform === 'wechat' ? `微信 · ${task.chatName ?? '群聊'}` : '手动'}
                        </span>
                        {task.priority === 'high' && !done ? <span className="qq-fb-tag qq-fb-tag--high">高优</span> : null}
                        {deadlineLabel ? (
                          <span className={`qq-fb-task__deadline${urgency !== 'normal' && !done ? (urgency === 'expired' ? ' is-expired' : ' is-advance') : ''}`}>
                            <Glyph name="clock" size={10} />
                            {deadlineLabel}
                          </span>
                        ) : null}
                        {task.platform === 'wechat' ? (
                          <button
                            type="button"
                            className="qq-fb-task__context"
                            title={`查看原话：${task.title}`}
                            onClick={() => openTaskContext(task)}
                          >
                            <Glyph name="chat" size={10} />
                            <span>查看原话</span>
                          </button>
                        ) : null}
                      </span>
                    </div>
                    <button
                      type="button"
                      className="qq-fb-task__del"
                      title="删除待办"
                      aria-label={`删除待办：${task.title}`}
                      disabled={busy}
                      onClick={() => void deleteTask(task.id)}
                    >
                      <Glyph name="trash" size={12} />
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </div>

        <form className="qq-fb-add" onSubmit={(event) => void handleAdd(event)} aria-label="快速添加待办">
          <div className="qq-fb-add__row">
            <input
              ref={inputRef}
              className="qq-fb-input"
              type="text"
              value={title}
              onChange={(event) => setTitle(event.target.value)}
              placeholder="快速添加待办，回车确认…"
              aria-label="快速添加待办内容"
              maxLength={200}
              spellCheck={false}
            />
            <button type="submit" className="qq-btn qq-btn--primary qq-fb-add__submit" disabled={adding || !title.trim()}>
              {adding ? '…' : '添加'}
            </button>
          </div>
          <div className="qq-fb-add__row qq-fb-add__row--sub">
            <div className="qq-fb-prio" role="group" aria-label="优先级">
              {PRIORITY_OPTIONS.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className={`qq-fb-prio__chip qq-prio-chip--${item.id}${priority === item.id ? ' is-active' : ''}`}
                  aria-pressed={priority === item.id}
                  onClick={() => setPriority(item.id)}
                >
                  {item.label}
                </button>
              ))}
            </div>
            <label className="qq-fb-deadline">
              <Glyph name="calendar" size={12} />
              <input
                className="qq-fb-input qq-fb-input--deadline"
                type="text"
                value={deadlineRaw}
                onChange={(event) => setDeadlineRaw(event.target.value)}
                placeholder="截止：明天 18:00"
                aria-label="截止时间"
                maxLength={40}
                spellCheck={false}
              />
            </label>
          </div>
        </form>

        <footer className="qq-fb-status">
          <span className="qq-fb-status__sync" title={syncText}>
            {syncText}
          </span>
          <span className="qq-fb-status__spacer" />
          <button
            type="button"
            className={`qq-fb-status__sync-btn${syncing ? ' is-busy' : ''}`}
            title="立即同步微信消息"
            aria-label="立即同步微信消息"
            disabled={syncing}
            onClick={() => void runSync('incremental')}
          >
            <Glyph name="sync" size={13} />
          </button>
          <span className="qq-fb-status__clock">{formatClock(now)}</span>
        </footer>

        {prefsPresence.mounted ? (
          <div
            className="qq-fb-prefs"
            role="dialog"
            aria-label="浮窗设置"
            data-phase={prefsPresence.phase}
            aria-hidden={!prefsOpen}
            style={{ pointerEvents: prefsOpen ? undefined : 'none' }}
            onTransitionEnd={prefsPresence.onTransitionEnd}
          >
            <header className="qq-fb-prefs__head">
              <strong>浮窗设置</strong>
              <button type="button" className="qq-fb-prefs__close" aria-label="关闭浮窗设置" onClick={() => setPrefsOpen(false)}>
                <Glyph name="close" size={10} />
              </button>
            </header>
            <div className="qq-fb-prefs__row">
              <span>置顶显示</span>
              <button
                type="button"
                role="switch"
                aria-checked={floatPinned}
                aria-label="置顶显示"
                className={`qq-switch qq-switch--sm${floatPinned ? ' is-on' : ''}`}
                onClick={() => void setFloatPinned(!floatPinned)}
              >
                <span className="qq-switch__thumb" />
              </button>
            </div>
            <label className="qq-fb-prefs__row qq-fb-prefs__row--slider">
              <span>
                不透明度 <em>{Math.round(floatOpacity * 100)}%</em>
              </span>
              <input
                type="range"
                min={85}
                max={100}
                step={1}
                value={Math.round(floatOpacity * 100)}
                onChange={(event) => setFloatOpacity(Number(event.target.value) / 100)}
                onPointerDown={() => setScrubbing(true)}
                onPointerUp={() => setScrubbing(false)}
                onPointerCancel={() => setScrubbing(false)}
                onBlur={() => setScrubbing(false)}
                aria-label="浮窗不透明度"
              />
            </label>
            <label className="qq-fb-prefs__row qq-fb-prefs__row--slider">
              <span>
                界面缩放 <em>{Math.round(floatZoom * 100)}%</em>
              </span>
              <input
                type="range"
                min={85}
                max={125}
                step={5}
                value={Math.round(floatZoom * 100)}
                onChange={(event) => setFloatZoom(Number(event.target.value) / 100)}
                onPointerDown={() => setScrubbing(true)}
                onPointerUp={() => setScrubbing(false)}
                onPointerCancel={() => setScrubbing(false)}
                onBlur={() => setScrubbing(false)}
                aria-label="浮窗界面缩放"
              />
            </label>
            <div className="qq-fb-prefs__actions">
              <button type="button" className="qq-btn qq-btn--sm qq-btn--primary" onClick={() => void handleOpenMain()}>
                打开主工作台
              </button>
              <button type="button" className="qq-btn qq-btn--sm" onClick={() => void handleCollapseToPill()}>
                收起为悬浮球
              </button>
            </div>
          </div>
        ) : null}

        <UndoBar />
        <ToastStack />
        <TaskContextModal />
      </div>
    </slots.FloatChrome>
  );
}
