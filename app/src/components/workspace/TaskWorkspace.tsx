import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { useAppStore } from '../../stores/appStore';
import { Collapsible, useFlipList, usePresence } from '../../motion';
import { useThemeSlots } from '../../themes/ThemeContext';
import { Glyph } from '../../themes/qq-2007/icons';
import { formatPercent } from '../../utils/format';
import {
  collectChatGroups,
  completionPercent,
  computeSnoozeDeadline,
  computeStats,
  countUrgent,
  filterAndSortTasks,
  groupTasksByBucket,
  DEFAULT_TASK_FILTER,
  type TaskBucketKey,
  type TaskFilter,
} from '../../utils/tasks';
import { useClock } from '../common/useClock';
import { ConnectionBanner } from '../common/ConnectionBanner';
import { UndoBar } from '../common/UndoBar';
import { KpiBar } from './KpiBar';
import { TaskCard } from './TaskCard';
import { TaskEditModal } from './TaskEditModal';
import { DismissNoiseModal } from './DismissNoiseModal';
import { QuickAddComposer, type QuickAddInput } from './QuickAddComposer';
import type { BulkTaskAction, SortMode, Task } from '../../api/types';

const SORT_OPTIONS: Array<{ id: SortMode; label: string }> = [
  { id: 'smart', label: '智能排序' },
  { id: 'deadline', label: '截止优先' },
  { id: 'priority', label: '优先级优先' },
  { id: 'created', label: '最新创建' },
];

function FlipTaskList({ signature, children }: { signature: string; children: ReactNode }) {
  const listRef = useRef<HTMLDivElement | null>(null);
  useFlipList(listRef, signature);
  return (
    <div className="qq-task-list" role="list" ref={listRef}>
      {children}
    </div>
  );
}

export function describeFilter(
  filter: TaskFilter,
  chatGroups?: readonly { key?: string; name: string }[],
): string {
  if (filter.chat) {
    const match = chatGroups?.find((group) => (group.key ?? group.name) === filter.chat || group.name === filter.chat);
    if (match?.name) return match.name;
    if (filter.chat.startsWith('name:')) return filter.chat.slice('name:'.length) || '微信群聊';
    if (filter.chat.startsWith('id:')) return '微信群聊';
    return filter.chat;
  }
  switch (filter.quickView) {
    case 'todo':
      return '待办中';
    case 'high':
      return '高优待办';
    case 'expired':
      return '已过期';
    case 'advance':
      return '提前提醒';
    case 'done':
      return '已完成';
    default:
      break;
  }
  if (filter.platform === 'wechat') return '微信消息';
  if (filter.platform === 'manual') return '手动创建';
  return '全部任务';
}

function isFilterActive(filter: TaskFilter): boolean {
  return (
    filter.quickView !== DEFAULT_TASK_FILTER.quickView ||
    filter.platform !== DEFAULT_TASK_FILTER.platform ||
    filter.chat !== null ||
    filter.q.trim() !== ''
  );
}

export interface TaskWorkspaceProps {
  /** Direction of the view-switch cross-glide (`forward` when entering, `back` when returning). */
  viewDirection?: 'forward' | 'back';
}

/** Center workspace (tasks view): sub-header, KPI strip, task cards, QQ composer. */
export function TaskWorkspace({ viewDirection = 'forward' }: TaskWorkspaceProps = {}) {
  const slots = useThemeSlots();
  const now = useClock(15_000);
  const viewPresence = usePresence(true, { exitMs: 180 });

  const tasks = useAppStore((state) => state.tasks);
  const doneTotal = useAppStore((state) => state.doneTotal);
  const filter = useAppStore((state) => state.filter);
  const sort = useAppStore((state) => state.sort);
  const syncing = useAppStore((state) => state.syncing);
  const syncProgress = useAppStore((state) => state.syncProgress);
  const deferredSessions = useAppStore((state) => state.deferredSessions);
  const updatingIds = useAppStore((state) => state.updatingIds);
  const creatingTask = useAppStore((state) => state.creatingTask);
  const clearingDone = useAppStore((state) => state.clearingDone);
  const bulkBusy = useAppStore((state) => state.bulkBusy);
  const composerFocusTick = useAppStore((state) => state.composerFocusTick);
  const bootstrapped = useAppStore((state) => state.bootstrapped);
  const loading = useAppStore((state) => state.loading);
  const connected = useAppStore((state) => state.connected);
  const providerMode = useAppStore((state) => state.providerMode);

  const setSort = useAppStore((state) => state.setSort);
  const resetFilter = useAppStore((state) => state.resetFilter);
  const refreshTasks = useAppStore((state) => state.refreshTasks);
  const createTask = useAppStore((state) => state.createTask);
  const updateTask = useAppStore((state) => state.updateTask);
  const toggleTaskStatus = useAppStore((state) => state.toggleTaskStatus);
  const deleteTask = useAppStore((state) => state.deleteTask);
  const clearDone = useAppStore((state) => state.clearDone);
  const bulkTasks = useAppStore((state) => state.bulkTasks);
  const copyDailyDigest = useAppStore((state) => state.copyDailyDigest);
  const runSync = useAppStore((state) => state.runSync);
  const pushToast = useAppStore((state) => state.pushToast);
  const openTaskContext = useAppStore((state) => state.openTaskContext);

  const [bucketed, setBucketed] = useState(false);
  const [collapsedBuckets, setCollapsedBuckets] = useState<Record<string, boolean>>({});
  const [batchMode, setBatchMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [editingTask, setEditingTask] = useState<Task | null>(null);
  const [noiseTask, setNoiseTask] = useState<Task | null>(null);
  const [overflowOpen, setOverflowOpen] = useState(false);
  const [confirmClearOpen, setConfirmClearOpen] = useState(false);
  const moreRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!overflowOpen) return;
    const onPointerDown = (event: globalThis.MouseEvent): void => {
      if (moreRef.current && event.target instanceof Node && moreRef.current.contains(event.target)) return;
      setOverflowOpen(false);
    };
    const onKeyDown = (event: globalThis.KeyboardEvent): void => {
      if (event.key !== 'Escape') return;
      if (event.isComposing || event.keyCode === 229) return;
      setOverflowOpen(false);
    };
    window.addEventListener('mousedown', onPointerDown);
    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.removeEventListener('mousedown', onPointerDown);
      window.removeEventListener('keydown', onKeyDown);
    };
  }, [overflowOpen]);

  const visibleTasks = useMemo(() => filterAndSortTasks(tasks, filter, sort, now), [tasks, filter, sort, now]);
  const buckets = useMemo(() => groupTasksByBucket(visibleTasks, now), [visibleTasks, now]);
  const selectedSet = useMemo(() => new Set(selectedIds), [selectedIds]);
  const selectedVisibleIds = useMemo(
    () => visibleTasks.filter((task) => selectedSet.has(task.id)).map((task) => task.id),
    [visibleTasks, selectedSet],
  );
  const stats = useMemo(() => computeStats(tasks), [tasks]);
  const urgent = useMemo(() => countUrgent(tasks, now), [tasks, now]);
  const chatGroups = useMemo(() => collectChatGroups(tasks), [tasks]);
  const completion = completionPercent(stats);
  const filtered = isFilterActive(filter);
  const title = describeFilter(filter, chatGroups);
  const doneCount = doneTotal ?? stats.done;

  const confirmCountRef = useRef(doneCount);
  if (confirmClearOpen && doneCount > 0) confirmCountRef.current = doneCount;
  const overflowPresence = usePresence(overflowOpen, { exitMs: 160 });
  const batchPresence = usePresence(batchMode, { exitMs: 180, value: selectedVisibleIds.length });
  const syncPresence = usePresence(Boolean(syncProgress), { exitMs: 180, value: syncProgress });
  const confirmPresence = usePresence(confirmClearOpen, { exitMs: 180, value: confirmCountRef.current });
  const editPresence = usePresence(Boolean(editingTask), { exitMs: 180, value: editingTask ?? undefined });
  const noisePresence = usePresence(Boolean(noiseTask), { exitMs: 180, value: noiseTask ?? undefined });
  const flatSignature = visibleTasks.map((task) => task.id).join('|');
  const batchCount = batchPresence.presentValue ?? 0;
  const confirmDoneCount = confirmPresence.presentValue ?? doneCount;
  const syncView = syncPresence.presentValue;
  const syncExiting = syncPresence.phase === 'exiting';
  const batchExiting = batchPresence.phase === 'exiting';
  const overflowExiting = overflowPresence.phase === 'exiting';
  const confirmExiting = confirmPresence.phase === 'exiting';

  const handleCreate = (input: QuickAddInput): Promise<boolean> => createTask(input);

  const handleRefresh = async (): Promise<void> => {
    await refreshTasks();
    pushToast('info', '待办列表已刷新');
  };

  const handleConfirmClear = async (): Promise<void> => {
    await clearDone();
    setConfirmClearOpen(false);
  };

  const toggleBatchMode = (): void => {
    const next = !batchMode;
    setBatchMode(next);
    if (!next) setSelectedIds([]);
  };

  const handleSelectChange = (id: string, selected: boolean): void => {
    setSelectedIds((current) => {
      if (selected) return current.includes(id) ? current : [...current, id];
      return current.filter((item) => item !== id);
    });
  };

  const handleSelectAll = (): void => {
    setSelectedIds(visibleTasks.map((task) => task.id));
  };

  const handleBulk = async (action: BulkTaskAction): Promise<void> => {
    if (selectedVisibleIds.length === 0) {
      pushToast('info', '请先选择要操作的待办');
      return;
    }
    const ok = await bulkTasks(selectedVisibleIds, action);
    if (ok) {
      setSelectedIds([]);
      setBatchMode(false);
    }
  };

  const handleQuickSnooze = async (task: Task): Promise<void> => {
    const ok = await updateTask(task.id, { deadline_raw: computeSnoozeDeadline('tomorrow', now) });
    if (ok) pushToast('info', '已顺延到明天 18:00');
  };

  const toggleBucket = (key: TaskBucketKey): void => {
    setCollapsedBuckets((current) => ({ ...current, [key]: !current[key] }));
  };

  const renderCard = (task: Task) => (
    <TaskCard
      key={task.id}
      task={task}
      now={now}
      busy={Boolean(updatingIds[task.id])}
      onToggle={(id) => void toggleTaskStatus(id)}
      onDelete={(id) => void deleteTask(id)}
      onViewContext={openTaskContext}
      onEdit={(item) => setEditingTask(item)}
      onQuickSnooze={(item) => void handleQuickSnooze(item)}
      onDismissNoise={(item) => setNoiseTask(item)}
      batchMode={batchMode}
      selected={selectedSet.has(task.id)}
      onSelectChange={handleSelectChange}
    />
  );

  return (
    <section
      className="qq-paper"
      aria-label="待办工作台"
      data-phase={viewPresence.phase}
      data-view-active="true"
      data-view-direction={viewDirection}
      onTransitionEnd={viewPresence.onTransitionEnd}
    >
      <header className="qq-paper__subhead">
        <div className="qq-paper__title-wrap">
          <span className="qq-paper__title-icon" aria-hidden="true">
            <Glyph name="tasks" size={17} />
          </span>
          <h1 className="qq-paper__title" title={title}>
            {title}
          </h1>
          <span className="qq-paper__count-pill" title="当前视图待办数">
            {visibleTasks.length} 条
          </span>
          {deferredSessions > 0 ? (
            <button
              type="button"
              className="qq-deferred-pill"
              title={`立即补扫 ${deferredSessions} 个活跃会话`}
              disabled={syncing}
              onClick={() => void runSync('incremental')}
            >
              <Glyph name="refresh" size={11} />
              <span>待补扫 {deferredSessions}</span>
            </button>
          ) : null}
        </div>
        <div className="qq-paper__actions">
          <button
            type="button"
            className="qq-btn qq-btn--ghost qq-btn--sm qq-btn--digest"
            onClick={() => void copyDailyDigest()}
            title="复制全部待办简报"
          >
            <Glyph name="mail" size={13} />
            <span className="qq-action-label-narrow">简报</span>
          </button>
          <button
            type="button"
            className={`qq-btn qq-btn--ghost qq-btn--sm${bucketed ? ' is-active' : ''}`}
            aria-pressed={bucketed}
            onClick={() => setBucketed((value) => !value)}
            title="按时间分桶查看"
          >
            <Glyph name="folder" size={13} />
            <span>分桶</span>
          </button>
          <button
            type="button"
            className={`qq-btn qq-btn--ghost qq-btn--sm${batchMode ? ' is-active' : ''}`}
            aria-pressed={batchMode}
            onClick={toggleBatchMode}
            title="批量选择待办"
          >
            <Glyph name="all" size={13} />
            <span>批量</span>
          </button>
          <label className="qq-sort">
            <span>排序</span>
            <select value={sort} onChange={(event) => setSort(event.target.value as SortMode)} aria-label="排序方式">
              {SORT_OPTIONS.map((option) => (
                <option key={option.id} value={option.id}>
                  {option.label}
                </option>
              ))}
            </select>
          </label>
          <div className="qq-paper__more" ref={moreRef}>
            <button
              type="button"
              className={`qq-btn qq-btn--ghost qq-btn--sm qq-paper__more-btn${overflowOpen ? ' is-active' : ''}`}
              aria-label="更多操作"
              aria-haspopup="menu"
              aria-expanded={overflowOpen}
              title="更多操作"
              onClick={() => setOverflowOpen((open) => !open)}
            >
              <span aria-hidden="true">⋯</span>
            </button>
            {overflowPresence.mounted ? (
              <div
                className="qq-paper__menu"
                role="menu"
                aria-label="更多操作"
                data-phase={overflowPresence.phase}
                inert={overflowExiting || undefined}
                aria-hidden={overflowExiting || undefined}
                onTransitionEnd={overflowPresence.onTransitionEnd}
              >
                <button
                  type="button"
                  role="menuitem"
                  className="qq-paper__menu-item"
                  onClick={() => {
                    setOverflowOpen(false);
                    void handleRefresh();
                  }}
                >
                  <Glyph name="refresh" size={12} />
                  <span>刷新</span>
                </button>
                <button
                  type="button"
                  role="menuitem"
                  className="qq-paper__menu-item"
                  disabled={clearingDone || doneCount === 0}
                  title={doneCount === 0 ? '没有已完成的待办' : `清除 ${doneCount} 条已完成待办`}
                  onClick={() => {
                    setOverflowOpen(false);
                    setConfirmClearOpen(true);
                  }}
                >
                  <Glyph name="trash" size={12} />
                  <span>{clearingDone ? '清除中…' : `清除已完成（${doneCount}）`}</span>
                </button>
              </div>
            ) : null}
          </div>
        </div>
      </header>

      <ConnectionBanner />

      <KpiBar stats={stats} completion={completion} expired={urgent.expired} advance={urgent.advance} />

      {syncPresence.mounted && syncView ? (
        <div
          className="qq-sync-strip"
          role="status"
          aria-live="polite"
          data-phase={syncPresence.phase}
          inert={syncExiting || undefined}
          aria-hidden={syncExiting || undefined}
          onTransitionEnd={syncPresence.onTransitionEnd}
        >
          <Glyph name="sync" size={14} className="qq-spin" />
          <span className="qq-sync-strip__text">{syncView.message}</span>
          <span className="qq-sync-strip__track">
            <span
              className="qq-sync-strip__fill"
              data-scale-fill="true"
              style={{ transform: `scaleX(${Math.max(4, syncView.percent) / 100})` }}
            />
          </span>
          <span className="qq-sync-strip__percent">{formatPercent(syncView.percent)}</span>
        </div>
      ) : null}

      <div className="qq-paper__list" role="region" aria-label="待办列表">
        {visibleTasks.length > 0 ? (
          bucketed ? (
            <div className="qq-bucket-list" role="list" aria-label="按时间分桶的待办列表">
              {buckets.map((bucket) => {
                const collapsed = Boolean(collapsedBuckets[bucket.key]);
                const bucketSignature = bucket.tasks.map((task) => task.id).join('|');
                return (
                  <section key={bucket.key} className="qq-bucket" data-bucket={bucket.key} role="listitem">
                    <button
                      type="button"
                      className="qq-bucket-head"
                      aria-expanded={!collapsed}
                      onClick={() => toggleBucket(bucket.key)}
                    >
                      <span
                        className={`qq-bucket-head__chevron qq-chevron${collapsed ? '' : ' is-open'}`}
                        aria-hidden="true"
                      >
                        <Glyph name="chevron-down" size={11} />
                      </span>
                      <span className="qq-bucket-head__name">{bucket.label}</span>
                      <span className="qq-bucket-head__count">{bucket.tasks.length}</span>
                    </button>
                    <Collapsible open={!collapsed}>
                      <FlipTaskList signature={bucketSignature}>{bucket.tasks.map(renderCard)}</FlipTaskList>
                    </Collapsible>
                  </section>
                );
              })}
            </div>
          ) : (
            <FlipTaskList signature={flatSignature}>{visibleTasks.map(renderCard)}</FlipTaskList>
          )
        ) : (
          <div className="qq-empty">
            <div className="qq-empty__art" aria-hidden="true">
              <slots.Mascot size={118} mood={filtered ? 'sleepy' : 'happy'} />
            </div>
            {!bootstrapped && loading ? (
              <p className="qq-empty__title">正在加载待办…</p>
            ) : providerMode === 'live' && !connected ? (
              <>
                <p className="qq-empty__title">核心服务未连接</p>
                <p className="qq-empty__sub">连接恢复后会自动载入本地待办。</p>
              </>
            ) : filtered ? (
              <>
                <p className="qq-empty__title">当前筛选下没有匹配的待办</p>
                <button type="button" className="qq-btn qq-btn--primary" onClick={resetFilter}>
                  清除全部筛选
                </button>
              </>
            ) : (
              <>
                <p className="qq-empty__title">还没有待办</p>
                <p className="qq-empty__sub">在下方添加一条，或点击顶部「立即同步」从微信群消息里提取。</p>
              </>
            )}
          </div>
        )}
      </div>

      {batchPresence.mounted ? (
        <div
          className="qq-batch-bar"
          role="region"
          aria-label="批量操作"
          data-phase={batchPresence.phase}
          inert={batchExiting || undefined}
          aria-hidden={batchExiting || undefined}
          onTransitionEnd={batchPresence.onTransitionEnd}
        >
          <span className="qq-batch-bar__count">已选 {batchCount} 项</span>
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--ghost"
            disabled={visibleTasks.length === 0 || batchExiting}
            onClick={handleSelectAll}
          >
            全选当前
          </button>
          <span className="qq-batch-bar__spacer" />
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--primary"
            disabled={bulkBusy || selectedVisibleIds.length === 0 || batchExiting}
            onClick={() => void handleBulk('done')}
          >
            批量完成
          </button>
          <button
            type="button"
            className="qq-btn qq-btn--sm"
            disabled={bulkBusy || selectedVisibleIds.length === 0 || batchExiting}
            onClick={() => void handleBulk('todo')}
          >
            设为待办
          </button>
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--danger"
            disabled={bulkBusy || selectedVisibleIds.length === 0 || batchExiting}
            onClick={() => void handleBulk('delete')}
          >
            批量删除
          </button>
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--ghost"
            disabled={batchExiting}
            onClick={toggleBatchMode}
          >
            退出
          </button>
        </div>
      ) : null}

      {batchMode ? null : <QuickAddComposer creating={creatingTask} focusSignal={composerFocusTick} onCreate={handleCreate} />}

      <UndoBar />
      {editPresence.mounted && editPresence.presentValue ? (
        <TaskEditModal
          task={editPresence.presentValue}
          open={Boolean(editingTask)}
          phase={editPresence.phase}
          exiting={editPresence.phase === 'exiting'}
          onTransitionEnd={editPresence.onTransitionEnd}
          onClose={() => setEditingTask(null)}
        />
      ) : null}
      {noisePresence.mounted && noisePresence.presentValue ? (
        <DismissNoiseModal
          task={noisePresence.presentValue}
          open={Boolean(noiseTask)}
          phase={noisePresence.phase}
          exiting={noisePresence.phase === 'exiting'}
          onTransitionEnd={noisePresence.onTransitionEnd}
          onClose={() => setNoiseTask(null)}
        />
      ) : null}
      {confirmPresence.mounted ? (
        <div
          className="qq-dialog-backdrop"
          data-phase={confirmPresence.phase}
          inert={confirmExiting || undefined}
          aria-hidden={confirmExiting || undefined}
          onTransitionEnd={confirmPresence.onTransitionEnd}
          onMouseDown={(event) => {
            if (confirmExiting) return;
            if (event.target === event.currentTarget) setConfirmClearOpen(false);
          }}
        >
          <div
            className="qq-dialog qq-clear-modal"
            role="dialog"
            aria-modal="true"
            aria-label="清除已完成"
            data-phase={confirmPresence.phase}
            inert={confirmExiting || undefined}
            aria-hidden={confirmExiting || undefined}
            onTransitionEnd={confirmPresence.onTransitionEnd}
            onMouseDown={(event) => event.stopPropagation()}
          >
            <header className="qq-dialog__titlebar">
              <span className="qq-dialog__title-icon" aria-hidden="true">
                <Glyph name="trash" size={14} />
              </span>
              <span className="qq-dialog__title">清除已完成</span>
              <button
                type="button"
                className="qq-dialog__close"
                aria-label="关闭清除确认"
                title="关闭 (Esc)"
                disabled={confirmExiting}
                onClick={() => setConfirmClearOpen(false)}
              >
                <Glyph name="close" size={11} />
              </button>
            </header>
            <div className="qq-dialog__body">
              <p className="qq-clear-modal__text">将删除全部 {confirmDoneCount} 条已完成待办</p>
            </div>
            <footer className="qq-dialog__foot">
              <div className="qq-dialog__actions">
                <button
                  type="button"
                  className="qq-btn qq-btn--sm"
                  onClick={() => setConfirmClearOpen(false)}
                  disabled={clearingDone || confirmExiting}
                >
                  取消
                </button>
                <button
                  type="button"
                  className="qq-btn qq-btn--primary qq-btn--sm"
                  disabled={clearingDone || confirmExiting}
                  onClick={() => void handleConfirmClear()}
                >
                  <Glyph name="check" size={12} />
                  <span>{clearingDone ? '清除中…' : '确认清除'}</span>
                </button>
              </div>
            </footer>
          </div>
        </div>
      ) : null}
    </section>
  );
}
