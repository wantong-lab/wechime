import {
  Fragment,
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type TransitionEvent,
} from 'react';
import type { Task } from '../../api/types';
import { useTopLayerEscape, type PresencePhase } from '../../motion';
import { useAppStore } from '../../stores/appStore';
import { EmblemIcon, Glyph, type GlyphName } from '../../themes/qq-2007/icons';
import { filterPaletteActions, parseQuickCreateQuery, searchPaletteTasks } from '../../utils/palette';

export interface CommandPaletteProps {
  onClose: () => void;
  /** Optional presence phase supplied by the parent presence owner. */
  phase?: PresencePhase;
  /** True while the palette is playing its exit transition. */
  exiting?: boolean;
  onTransitionEnd?: (event: TransitionEvent<HTMLElement>) => void;
}

interface ActionItem {
  kind: 'action';
  key: string;
  label: string;
  hint: string;
  icon: GlyphName;
  keywords?: string;
  badge?: string;
  run: () => void;
}

interface TaskItem {
  kind: 'task';
  key: string;
  task: Task;
}

type PaletteItem = ActionItem | TaskItem;

const PRIORITY_LABEL: Record<string, string> = { high: '高优', normal: '普通', low: '低优' };

/**
 * Retro QQ 2007 Cmd+K command palette — instant filtering over quick actions
 * and live tasks, full keyboard navigation, and `>` quick-create syntax.
 */
export function CommandPalette({
  onClose,
  phase,
  exiting: exitingProp,
  onTransitionEnd,
}: CommandPaletteProps) {
  const exiting = exitingProp ?? phase === 'exiting';
  const tasks = useAppStore((state) => state.tasks);
  const syncing = useAppStore((state) => state.syncing);
  const runSync = useAppStore((state) => state.runSync);
  const focusComposer = useAppStore((state) => state.focusComposer);
  const toggleFloat = useAppStore((state) => state.toggleFloat);
  const togglePill = useAppStore((state) => state.togglePill);
  const setActiveView = useAppStore((state) => state.setActiveView);
  const resetFilter = useAppStore((state) => state.resetFilter);
  const setSearchQuery = useAppStore((state) => state.setSearchQuery);
  const createTask = useAppStore((state) => state.createTask);
  const openTaskContext = useAppStore((state) => state.openTaskContext);
  const openChatSearch = useAppStore((state) => state.openChatSearch);
  const copyDailyDigest = useAppStore((state) => state.copyDailyDigest);

  const [query, setQuery] = useState('');
  const [activeIndex, setActiveIndex] = useState(0);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);
  const composingRef = useRef(false);

  // Restore focus to the trigger on exit (and on unmount, whichever comes first).
  const rootRef = useRef<HTMLDivElement | null>(null);
  const returnFocusRef = useRef<HTMLElement | null>(null);
  const wasActiveRef = useRef(false);
  if (!exiting && !wasActiveRef.current) {
    returnFocusRef.current =
      typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
  }
  wasActiveRef.current = !exiting;

  const restoreFocus = (): void => {
    const previous = returnFocusRef.current;
    returnFocusRef.current = null;
    if (!previous || !previous.isConnected || typeof previous.focus !== 'function') return;
    const root = rootRef.current;
    const current = typeof document !== 'undefined' ? document.activeElement : null;
    const focusInside = Boolean(root && current && root.contains(current));
    const focusOnBody = !current || current === document.body || current === document.documentElement;
    // Never steal focus when an action already moved it somewhere intentional (e.g. composer).
    if (!focusInside && !focusOnBody) return;
    try {
      previous.focus();
    } catch {
      // non-layout test environments may not implement focus cleanly
    }
  };

  useEffect(() => {
    if (!exiting) inputRef.current?.focus();
  }, [exiting]);

  useEffect(() => {
    if (exiting) restoreFocus();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [exiting]);

  useEffect(
    () => () => {
      restoreFocus();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  );

  // Top-layer Escape with the triple IME guard; disabled while exiting so the
  // layer underneath becomes reachable immediately.
  useTopLayerEscape(!exiting, onClose, () => composingRef.current);

  const items = useMemo<PaletteItem[]>(() => {
    const parsed = parseQuickCreateQuery(query);
    const trimmed = query.trim();
    const makeCreateItem = (title: string, key: string, badge: string): ActionItem => ({
      kind: 'action',
      key,
      label: `快速新建「${title}」`,
      hint: '按 Enter 直接创建为手动待办',
      icon: 'new',
      badge,
      run: () => {
        onClose();
        void createTask({ title });
      },
    });
    const taskItem = (task: Task, index: number): TaskItem => ({
      kind: 'task',
      key: `task:${task.id}:${index}`,
      task,
    });

    if (parsed.isQuickCreate) {
      if (!parsed.title) return [];
      const out: PaletteItem[] = [makeCreateItem(parsed.title, 'create:quick', '新建')];
      out.push(...searchPaletteTasks(tasks, parsed.title).map((task, index) => taskItem(task, index)));
      return out;
    }

    const actionDefs: Array<Omit<ActionItem, 'kind' | 'run'> & { run: () => void }> = [
      {
        key: 'act:sync',
        label: '立即同步微信',
        hint: syncing ? '同步进行中' : '增量扫描微信本地数据库并提取新待办',
        icon: 'sync',
        keywords: 'sync 同步 微信 incremental 立即',
        run: () => {
          onClose();
          void runSync('incremental');
        },
      },
      {
        key: 'act:lookback',
        label: '补扫 3h',
        hint: '补扫最近 3 小时的微信群消息',
        icon: 'lookback',
        keywords: 'lookback 补扫 3h 三小时',
        run: () => {
          onClose();
          void runSync('rescan', 3);
        },
      },
      {
        key: 'act:new',
        label: '新建待办',
        hint: '聚焦快速添加输入框',
        icon: 'new',
        keywords: 'new 新建 添加 聚焦 composer',
        run: () => {
          onClose();
          focusComposer();
        },
      },
      {
        key: 'act:float',
        label: '打开/隐藏置顶浮窗',
        hint: '切换 QQ 2007 置顶浮窗显示状态',
        icon: 'float',
        keywords: 'float 浮窗 置顶 打开 隐藏',
        run: () => {
          onClose();
          void toggleFloat();
        },
      },
      {
        key: 'act:pill',
        label: '切到边缘悬浮球',
        hint: '显示或隐藏屏幕边缘的 QQ 玻璃胶囊',
        icon: 'pill',
        keywords: 'pill 悬浮球 边缘 切换',
        run: () => {
          onClose();
          void togglePill();
        },
      },
      {
        key: 'act:digest',
        label: '复制全部待办简报',
        hint: '复制全部待办简报到剪贴板',
        icon: 'mail',
        keywords: 'digest 简报 全部待办 今日待办 复制 总结 daily markdown',
        run: () => {
          onClose();
          void copyDailyDigest();
        },
      },
      {
        key: 'act:settings',
        label: '打开同步与 AI 设置',
        hint: '数据库、AI 引擎与同步设置',
        icon: 'settings',
        keywords: 'settings 设置 同步 ai 配置',
        run: () => {
          onClose();
          setActiveView('settings');
        },
      },
      {
        key: 'act:quick',
        label: '快速新建',
        hint: '输入 > 标题 回车创建',
        icon: 'new',
        keywords: 'quick create 快速新建 直接创建',
        run: () => {
          onClose();
          focusComposer();
        },
      },
      {
        key: 'act:chatsearch',
        label: '检索微信聊天记录（查聊天）',
        hint: '检索本地微信聊天记录并查看上下文',
        icon: 'search',
        keywords: 'chatsearch 查聊天 检索 搜索 聊天记录 上下文 历史 wechat chat',
        run: () => {
          onClose();
          openChatSearch();
        },
      },
    ];

    // For non-empty queries the quick-create option is the explicit
    // `快速新建「query」` result (always appended), never the empty-input action.
    const baseActions = trimmed ? actionDefs.filter((def) => def.key !== 'act:quick') : actionDefs;
    const filteredActions = filterPaletteActions(baseActions, query);
    const actionItems: PaletteItem[] = filteredActions.map((def) => ({ kind: 'action', ...def }));
    const taskItems: PaletteItem[] = searchPaletteTasks(tasks, query).map((task, index) => taskItem(task, index));
    const out = [...actionItems, ...taskItems];
    if (trimmed) {
      out.push(makeCreateItem(trimmed, 'create:query', '快速新建'));
    }
    return out;
  }, [query, tasks, syncing, onClose, createTask, focusComposer, runSync, setActiveView, toggleFloat, togglePill, copyDailyDigest, openChatSearch]);

  const safeActive = items.length === 0 ? -1 : Math.max(0, Math.min(activeIndex, items.length - 1));

  useEffect(() => {
    if (safeActive < 0) return;
    const element = listRef.current?.querySelector<HTMLElement>(`[data-palette-index="${safeActive}"]`);
    if (element && typeof element.scrollIntoView === 'function') {
      element.scrollIntoView({ block: 'nearest' });
    }
  }, [safeActive, items.length]);

  const selectItem = (item: PaletteItem | undefined): void => {
    if (!item || exiting) return;
    if (item.kind === 'action') {
      item.run();
      return;
    }
    const task = item.task;
    onClose();
    setActiveView('tasks');
    resetFilter();
    setSearchQuery(task.title);
    if (task.platform === 'wechat') openTaskContext(task);
  };

  const moveActive = (delta: 1 | -1): void => {
    setActiveIndex((current) => {
      if (items.length === 0) return 0;
      const safe = Math.max(0, Math.min(current, items.length - 1));
      return (safe + delta + items.length) % items.length;
    });
  };

  const handleInputKeyDown = (event: KeyboardEvent<HTMLInputElement>): void => {
    if (exiting) return;
    // IME composition guard: pressing Enter/arrows while a Chinese pinyin
    // candidate window is open must commit/cancel the IME text only.
    if (composingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === 'ArrowDown') {
      event.preventDefault();
      moveActive(1);
    } else if (event.key === 'ArrowUp') {
      event.preventDefault();
      moveActive(-1);
    } else if (event.key === 'Enter') {
      event.preventDefault();
      selectItem(items[safeActive]);
    }
  };

  const handleBackdropMouseDown = (event: MouseEvent<HTMLDivElement>): void => {
    if (exiting) return;
    if (event.target === event.currentTarget) onClose();
  };

  type ItemCategory = 'action' | 'task' | 'create';
  const categoryOf = (item: PaletteItem): ItemCategory => {
    if (item.kind === 'task') return 'task';
    return item.key.startsWith('create:') ? 'create' : 'action';
  };
  const categoryLabels: Record<ItemCategory, string> = {
    action: '快捷操作',
    task: '实时待办',
    create: '快速新建',
  };
  const categoryCounts: Record<ItemCategory, number> = { action: 0, task: 0, create: 0 };
  for (const item of items) categoryCounts[categoryOf(item)] += 1;
  const parsedQuery = parseQuickCreateQuery(query);
  const emptyHint =
    parsedQuery.isQuickCreate && !parsedQuery.title
      ? '在 > 后输入待办标题，按 Enter 新建'
      : '没有匹配的命令或待办';

  const renderItem = (entry: { item: PaletteItem; index: number }) => {
    const { item, index } = entry;
    const active = index === safeActive;
    if (item.kind === 'action') {
      return (
        <button
          key={item.key}
          id={`qq-cmdk-item-${index}`}
          type="button"
          role="option"
          aria-selected={active}
          className={`qq-cmdk__item${active ? ' is-active' : ''}`}
          data-palette-index={index}
          data-item-kind="action"
          onMouseEnter={() => setActiveIndex(index)}
          onMouseDown={(event) => event.preventDefault()}
          onClick={() => selectItem(item)}
        >
          <span className="qq-cmdk__item-icon" aria-hidden="true">
            <Glyph name={item.icon} size={16} />
          </span>
          <span className="qq-cmdk__item-main">
            <span className="qq-cmdk__item-label">{item.label}</span>
            <span className="qq-cmdk__item-hint">{item.hint}</span>
          </span>
          {item.badge ? <span className="qq-cmdk__tag qq-cmdk__tag--new">{item.badge}</span> : <Glyph name="chevron-right" size={12} />}
        </button>
      );
    }
    const task = item.task;
    const deadline = task.deadlineRaw ?? (task.deadline ? task.deadline.slice(0, 16).replace('T', ' ') : '');
    const meta = task.platform === 'wechat' ? `微信 · ${task.chatName ?? '未知群聊'}` : '手动创建';
    const hintParts = [meta];
    if (deadline) hintParts.push(deadline);
    if (task.detail) hintParts.push(task.detail);
    return (
      <button
        key={item.key}
        id={`qq-cmdk-item-${index}`}
        type="button"
        role="option"
        aria-selected={active}
        className={`qq-cmdk__item${active ? ' is-active' : ''}`}
        data-palette-index={index}
        data-item-kind="task"
        data-task-id={task.id}
        onMouseEnter={() => setActiveIndex(index)}
        onMouseDown={(event) => event.preventDefault()}
        onClick={() => selectItem(item)}
      >
        <span className={`qq-cmdk__item-icon qq-cmdk__item-icon--${task.platform}`} aria-hidden="true">
          <Glyph name={task.platform === 'wechat' ? 'wechat' : 'manual'} size={16} />
        </span>
        <span className="qq-cmdk__item-main">
          <span className="qq-cmdk__item-label">{task.title}</span>
          <span className="qq-cmdk__item-hint">{hintParts.join(' · ')}</span>
        </span>
        <span className="qq-cmdk__item-meta">
          {task.status === 'done' ? (
            <span className="qq-cmdk__tag qq-cmdk__tag--done">已完成</span>
          ) : (
            <span className={`qq-cmdk__tag qq-cmdk__tag--${task.priority}`}>{PRIORITY_LABEL[task.priority] ?? '普通'}</span>
          )}
          <span className="qq-cmdk__time">{task.deadline ? deadline : ''}</span>
        </span>
      </button>
    );
  };

  return (
    <div
      ref={rootRef}
      className="qq-cmdk"
      data-phase={phase}
      inert={exiting || undefined}
      aria-hidden={exiting || undefined}
      onTransitionEnd={onTransitionEnd}
      onMouseDown={handleBackdropMouseDown}
    >
      <div
        id="RetroCommandPalette"
        className="qq-cmdk__dialog"
        data-phase={phase}
        role="dialog"
        aria-modal="true"
        aria-label="命令面板"
        inert={exiting || undefined}
        aria-hidden={exiting || undefined}
        onTransitionEnd={onTransitionEnd}
        onMouseDown={(event) => event.stopPropagation()}
      >
        <header className="qq-cmdk__titlebar">
          <span className="qq-cmdk__titlebar-emblem" aria-hidden="true">
            <EmblemIcon size={17} />
          </span>
          <span className="qq-cmdk__titlebar-title">命令面板</span>
          <button type="button" className="qq-cmdk__close" aria-label="关闭命令面板" onClick={onClose}>
            <Glyph name="close" size={11} />
          </button>
        </header>

        <div className="qq-cmdk__search">
          <span className="qq-cmdk__search-icon" aria-hidden="true">
            <Glyph name="search" size={16} />
          </span>
          <input
            ref={inputRef}
            className="qq-cmdk__input"
            type="text"
            value={query}
            onChange={(event) => {
              setQuery(event.target.value);
              setActiveIndex(0);
            }}
            onKeyDown={handleInputKeyDown}
            onCompositionStart={() => {
              composingRef.current = true;
            }}
            onCompositionEnd={() => {
              composingRef.current = false;
            }}
            placeholder="输入命令、搜索待办，或输入 > 标题 快速新建…"
            aria-label="命令面板搜索"
            aria-controls="qq-cmdk-list"
            aria-activedescendant={safeActive >= 0 ? `qq-cmdk-item-${safeActive}` : undefined}
            autoComplete="off"
            spellCheck={false}
            maxLength={200}
          />
          <kbd className="qq-cmdk__kbd">Esc</kbd>
        </div>

        <div className="qq-cmdk__body" ref={listRef} id="qq-cmdk-list" role="listbox" aria-label="命令与待办列表">
          {items.length === 0 ? (
            <div className="qq-cmdk__empty">
              <Glyph name="search" size={26} />
              <span>{emptyHint}</span>
            </div>
          ) : (
            items.map((item, index) => {
              const category = categoryOf(item);
              const previousCategory = index > 0 ? categoryOf(items[index - 1]!) : null;
              return (
                <Fragment key={item.key}>
                  {category !== previousCategory ? (
                    <div className="qq-cmdk__section-label" aria-label={categoryLabels[category]}>
                      <span>{categoryLabels[category]}</span>
                      <span>{categoryCounts[category]}</span>
                    </div>
                  ) : null}
                  {renderItem({ item, index })}
                </Fragment>
              );
            })
          )}
        </div>

        <footer className="qq-cmdk__foot">
          <span className="qq-cmdk__foot-hints">
            <kbd>↑</kbd>
            <kbd>↓</kbd> 选择 · <kbd>Enter</kbd> 确认 · <kbd>Esc</kbd> 关闭
          </span>
        </footer>
      </div>
    </div>
  );
}

export default CommandPalette;
