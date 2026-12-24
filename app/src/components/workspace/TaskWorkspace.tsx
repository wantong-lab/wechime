import { useMemo, useState } from 'react';
import { useAppStore } from '../../stores/appStore';
import { useThemeSlots } from '../../themes/ThemeContext';
import { Glyph } from '../../themes/qq-2007/icons';
import { formatPercent } from '../../utils/format';
import {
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

export function describeFilter(filter: TaskFilter): string {
  if (filter.chat) return `群聊 · ${filter.chat}`;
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
  if (filter.platform === 'wechat') return '微信来源';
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

/** Center workspace (tasks view): sub-header, KPI strip, task cards, QQ composer. */
export function TaskWorkspace() {
  const slots = useThemeSlots();
  const now = useClock(15_000);

  const tasks = useAppStore((state) => state.tasks);
  const filter = useAppStore((state) => state.filter);
  const sort = useAppStore((state) => state.sort);
  const syncProgress = useAppStore((state) => state.syncProgress);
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
  const pushToast = useAppStore((state) => state.pushToast);
  const openTaskContext = useAppStore((state) => state.openTaskContext);
  const openChatSearch = useAppStore((state) => state.openChatSearch);

  const [bucketed, setBucketed] = useState(false);
  const [collapsedBuckets, setCollapsedBuckets] = useState<Record<string, boolean>>({});
  const [batchMode, setBatchMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [editingTask, setEditingTask] = useState<Task | null>(null);
  const [noiseTask, setNoiseTask] = useState<Task | null>(null);

  const visibleTasks = useMemo(() => filterAndSortTasks(tasks, filter, sort, now), [tasks, filter, sort, now]);
  const buckets = useMemo(() => groupTasksByBucket(visibleTasks, now), [visibleTasks, now]);
  const selectedSet = useMemo(() => new Set(selectedIds), [selectedIds]);
  const selectedVisibleIds = useMemo(
    () => visibleTasks.filter((task) => selectedSet.has(task.id)).map((task) => task.id),
    [visibleTasks, selectedSet],
  );
  const stats = useMemo(() => computeStats(tasks), [tasks]);
  const urgent = useMemo(() => countUrgent(tasks, now), [tasks, now]);
  const completion = completionPercent(stats);
  const filtered = isFilterActive(filter);
  const title = describeFilter(filter);

  const handleCreate = (input: QuickAddInput): Promise<boolean> => createTask(input);

  const handleRefresh = async (): Promise<void> => {
    await refreshTasks();
    pushToast('info', '待办列表已刷新');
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

  // Keep the urgency helper referenced for the card render path consumers.
  return (
    <section className="qq-paper" aria-label="待办工作台">
      <header className="qq-paper__subhead">
        <div className="qq-paper__title-wrap">
          <span className="qq-paper__title-icon" aria-hidden="true">
            <Glyph name="tasks" size={17} />
          </span>
          <h1 className="qq-paper__title">待办工作台</h1>
          <span className="qq-paper__title-sep" aria-hidden="true">
            ·
          </span>
          <span className="qq-paper__crumb" title={title}>
            {title}
          </span>
          <span className="qq-paper__count-pill" title="当前视图待办数">
            {visibleTasks.length} 条
          </span>
        </div>
        <div className="qq-paper__actions">
          <button
            type="button"
            className="qq-btn qq-btn--ghost qq-btn--sm qq-btn--digest"
            onClick={() => void copyDailyDigest()}
            title="复制今日待办简报（Markdown）"
          >
            <Glyph name="mail" size={13} />
            <span className="qq-action-label-narrow">简报</span>
          </button>
          <button
            type="button"
            className="qq-btn qq-btn--ghost qq-btn--sm qq-btn--chatsearch"
            onClick={openChatSearch}
            title="只读检索本地微信聊天记录（查聊天）"
          >
            <Glyph name="search" size={13} />
            <span>查聊天</span>
          </button>
          <button
            type="button"
            className={`qq-btn qq-btn--ghost qq-btn--sm${bucketed ? ' is-active' : ''}`}
            aria-pressed={bucketed}
            onClick={() => setBucketed((value) => !value)}
            title="按时间分桶查看（QQ 好友分组风格）"
          >
            <Glyph name="folder" size={13} />
            <span>分桶</span>
          </button>
          <button
            type="button"
            className={`qq-btn qq-btn--ghost qq-btn--sm${batchMode ? ' is-active' : ''}`}
            aria-pressed={batchMode}
            onClick={toggleBatchMode}
            title="批量选择待办并执行完成 / 设为待办 / 删除"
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
          <button
            type="button"
            className="qq-btn qq-btn--ghost qq-btn--sm"
            onClick={() => void handleRefresh()}
            title="重新拉取待办列表"
          >
            <Glyph name="refresh" size={13} />
            <span>刷新</span>
          </button>
          <button
            type="button"
            className="qq-btn qq-btn--ghost qq-btn--sm"
            onClick={() => void clearDone()}
            disabled={clearingDone || stats.done === 0}
            title={stats.done === 0 ? '没有已完成的待办' : `清除 ${stats.done} 条已完成待办`}
          >
            <Glyph name="trash" size={13} />
            <span>{clearingDone ? '清除中…' : '清除已完成'}</span>
          </button>
        </div>
      </header>

      <ConnectionBanner />

      <KpiBar stats={stats} completion={completion} expired={urgent.expired} advance={urgent.advance} />

      {syncProgress ? (
        <div className="qq-sync-strip" role="status" aria-live="polite">
          <Glyph name="sync" size={14} className="qq-spin" />
          <span className="qq-sync-strip__text">{syncProgress.message}</span>
          <span className="qq-sync-strip__track">
            <span className="qq-sync-strip__fill" style={{ width: `${Math.max(4, syncProgress.percent)}%` }} />
          </span>
          <span className="qq-sync-strip__percent">{formatPercent(syncProgress.percent)}</span>
        </div>
      ) : null}

      <div className="qq-paper__list" role="region" aria-label="待办列表">
        {visibleTasks.length > 0 ? (
          bucketed ? (
            <div className="qq-bucket-list" role="list" aria-label="按时间分桶的待办列表">
              {buckets.map((bucket) => {
                const collapsed = Boolean(collapsedBuckets[bucket.key]);
                return (
                  <section key={bucket.key} className="qq-bucket" data-bucket={bucket.key} role="listitem">
                    <button
                      type="button"
                      className="qq-bucket-head"
                      aria-expanded={!collapsed}
                      onClick={() => toggleBucket(bucket.key)}
                    >
                      <span className="qq-bucket-head__chevron" aria-hidden="true">
                        <Glyph name={collapsed ? 'chevron-right' : 'chevron-down'} size={11} />
                      </span>
                      <span className="qq-bucket-head__name">{bucket.label}</span>
                      <span className="qq-bucket-head__count">{bucket.tasks.length}</span>
                    </button>
                    {!collapsed ? (
                      <div className="qq-task-list" role="list">
                        {bucket.tasks.map(renderCard)}
                      </div>
                    ) : null}
                  </section>
                );
              })}
            </div>
          ) : (
            <div className="qq-task-list" role="list">
              {visibleTasks.map(renderCard)}
            </div>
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
                <p className="qq-empty__sub">启动 core-daemon 后会自动载入本地待办；也可以先切回 Mock 预览模式体验界面。</p>
              </>
            ) : filtered ? (
              <>
                <p className="qq-empty__title">当前筛选下没有匹配的待办</p>
                <p className="qq-empty__sub">换个快捷视图，或者清空搜索关键词再试试。</p>
                <button type="button" className="qq-btn qq-btn--primary" onClick={resetFilter}>
                  清除全部筛选
                </button>
              </>
            ) : (
              <>
                <p className="qq-empty__title">还没有待办，小蓝已经就位！</p>
                <p className="qq-empty__sub">在下方输入框添加第一条手动待办，或者点击顶部「立即同步」从微信群消息里提取。</p>
              </>
            )}
          </div>
        )}
      </div>

      {batchMode ? (
        <div className="qq-batch-bar" role="region" aria-label="批量操作">
          <span className="qq-batch-bar__count">已选 {selectedVisibleIds.length} 项</span>
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--ghost"
            disabled={visibleTasks.length === 0}
            onClick={handleSelectAll}
          >
            全选当前
          </button>
          <span className="qq-batch-bar__spacer" />
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--primary"
            disabled={bulkBusy || selectedVisibleIds.length === 0}
            onClick={() => void handleBulk('done')}
          >
            批量完成
          </button>
          <button
            type="button"
            className="qq-btn qq-btn--sm"
            disabled={bulkBusy || selectedVisibleIds.length === 0}
            onClick={() => void handleBulk('todo')}
          >
            设为待办
          </button>
          <button
            type="button"
            className="qq-btn qq-btn--sm qq-btn--danger"
            disabled={bulkBusy || selectedVisibleIds.length === 0}
            onClick={() => void handleBulk('delete')}
          >
            批量删除
          </button>
          <button type="button" className="qq-btn qq-btn--sm qq-btn--ghost" onClick={toggleBatchMode}>
            退出
          </button>
        </div>
      ) : null}

      <QuickAddComposer creating={creatingTask} focusSignal={composerFocusTick} onCreate={handleCreate} />

      <UndoBar />
      {editingTask ? <TaskEditModal task={editingTask} onClose={() => setEditingTask(null)} /> : null}
      {noiseTask ? <DismissNoiseModal task={noiseTask} onClose={() => setNoiseTask(null)} /> : null}
    </section>
  );
}
