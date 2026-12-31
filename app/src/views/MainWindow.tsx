import { useEffect, useMemo, useRef, useState } from 'react';
import { usePresence } from '../motion';
import { useAppStore } from '../stores/appStore';
import { useTheme } from '../themes/ThemeContext';
import type { BuddyMood, BuddyQuickAction, ToolbarAction, ToolbarActionId } from '../themes/types';
import { useClock } from '../components/common/useClock';
import { ToastStack } from '../components/common/ToastStack';
import { UndoBar } from '../components/common/UndoBar';
import { FeedbackManagerModal } from '../components/feedback/FeedbackManagerModal';
import { CommandPalette } from '../components/command/CommandPalette';
import { ChatSearchModal } from '../components/chat/ChatSearchModal';
import { TaskContextModal } from '../components/context/TaskContextModal';
import { TaskWorkspace } from '../components/workspace/TaskWorkspace';
import { SettingsTab } from '../components/workspace/SettingsTab';
import {
  buildBuddyBubble,
  buildPlatforms,
  buildQuickViews,
  buildSyncText,
  backendLabel,
} from './selectors';
import { collectChatGroups, completionPercent, computeStats } from '../utils/tasks';
import { formatLatency, formatRelativeTime } from '../utils/format';
import { isEditableTarget } from '../utils/clipboard';

/** Main 3-column QQ 2007 workspace (1160×740): Sidebar | Paper Workspace | Buddy Panel. */
export function MainWindow() {
  const theme = useTheme();
  const slots = theme.slots;
  const now = useClock(15_000);
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [viewDirection, setViewDirection] = useState<'forward' | 'back'>('forward');
  const previousViewRef = useRef<'tasks' | 'settings'>('tasks');

  const feedbackManagerOpen = useAppStore((state) => state.feedbackManagerOpen);

  useEffect(() => {
    if (feedbackManagerOpen) setPaletteOpen(false);
  }, [feedbackManagerOpen]);

  useEffect(() => {
    const onGlobalKey = (event: KeyboardEvent): void => {
      const state = useAppStore.getState();
      if ((event.metaKey || event.ctrlKey) && !event.altKey && event.key.toLowerCase() === 'k') {
        // The feedback manager owns the top layer; Cmd/Ctrl+K must not open behind it.
        if (state.feedbackManagerOpen || document.querySelector('.qq-feedback-manager')) {
          event.preventDefault();
          return;
        }
        event.preventDefault();
        setPaletteOpen((open) => !open);
        return;
      }
      const undoCombo = (event.metaKey || event.ctrlKey) && !event.shiftKey && event.key.toLowerCase() === 'z';
      if (!undoCombo) return;
      // IME composition uses Ctrl/Cmd+Z internally — never hijack it.
      if (event.isComposing || event.keyCode === 229) return;
      // Native text editing undo stays authoritative inside inputs/textareas,
      // including inputs nested in the feedback manager or other dialogs.
      if (isEditableTarget(event.target)) return;
      if (state.feedbackManagerOpen) {
        event.preventDefault();
        return;
      }
      // A foreground dialog (e.g. dismiss confirmation) blocks background undo.
      if (document.querySelector('.qq-dismiss-modal, .qq-edit-modal, .qq-feedback-manager')) return;
      if (!state.undoEntry) return;
      // A modified feedback record requires an explicit click; never auto-confirm via Cmd+Z.
      if (state.undoEntry.kind === 'dismiss' && state.undoEntry.conflict) {
        event.preventDefault();
        return;
      }
      event.preventDefault();
      void state.undoLast();
    };
    window.addEventListener('keydown', onGlobalKey);
    return () => window.removeEventListener('keydown', onGlobalKey);
  }, []);

  const activeView = useAppStore((state) => state.activeView);
  const settingsSection = useAppStore((state) => state.settingsSection);
  const tasks = useAppStore((state) => state.tasks);
  const filter = useAppStore((state) => state.filter);
  const syncing = useAppStore((state) => state.syncing);
  const syncProgress = useAppStore((state) => state.syncProgress);
  const lastSyncSummary = useAppStore((state) => state.lastSyncSummary);
  const health = useAppStore((state) => state.health);
  const wechat = useAppStore((state) => state.wechat);
  const config = useAppStore((state) => state.config);
  const llmTest = useAppStore((state) => state.llmTest);
  const providerMode = useAppStore((state) => state.providerMode);
  const connected = useAppStore((state) => state.connected);
  const hostStatus = useAppStore((state) => state.hostStatus);
  const floatVisible = useAppStore((state) => state.floatVisible);
  const pillVisible = useAppStore((state) => state.pillVisible);
  const chatSearchOpen = useAppStore((state) => state.chatSearchOpen);

  const palettePresence = usePresence(paletteOpen, { exitMs: 180 });
  const chatSearchPresence = usePresence(chatSearchOpen, { exitMs: 180 });

  useEffect(() => {
    if (previousViewRef.current === activeView) return;
    setViewDirection(previousViewRef.current === 'settings' && activeView === 'tasks' ? 'back' : 'forward');
    previousViewRef.current = activeView;
  }, [activeView]);

  const setActiveView = useAppStore((state) => state.setActiveView);
  const openSettings = useAppStore((state) => state.openSettings);
  const setQuickView = useAppStore((state) => state.setQuickView);
  const setPlatform = useAppStore((state) => state.setPlatform);
  const setChatFilter = useAppStore((state) => state.setChatFilter);
  const setSearchQuery = useAppStore((state) => state.setSearchQuery);
  const focusComposer = useAppStore((state) => state.focusComposer);
  const runSync = useAppStore((state) => state.runSync);
  const toggleFloat = useAppStore((state) => state.toggleFloat);
  const togglePill = useAppStore((state) => state.togglePill);
  const openChatSearch = useAppStore((state) => state.openChatSearch);
  const windowMinimize = useAppStore((state) => state.windowMinimize);
  const windowToggleMaximize = useAppStore((state) => state.windowToggleMaximize);
  const windowCloseOrHide = useAppStore((state) => state.windowCloseOrHide);

  const stats = useMemo(() => computeStats(tasks), [tasks]);
  const completion = completionPercent(stats);
  const chatGroups = useMemo(() => collectChatGroups(tasks), [tasks]);
  const quickViews = useMemo(() => buildQuickViews(tasks, now), [tasks, now]);
  const platforms = useMemo(() => buildPlatforms(tasks), [tasks]);

  const mascotName = theme.manifest.visual.buddyName;
  const bubbleText = useMemo(
    () =>
      buildBuddyBubble({
        mascotName,
        syncing,
        mode: providerMode,
        connected,
        stats,
        tasks,
        now,
      }),
    [mascotName, syncing, providerMode, connected, stats, tasks, now],
  );

  const syncText = buildSyncText({
    syncing,
    progressMessage: syncProgress?.message,
    lastSyncSummary,
    healthLastSync: health?.lastSync ?? null,
    now,
  });
  const lastSyncLabel = lastSyncSummary
    ? formatRelativeTime(lastSyncSummary.at, now)
    : health?.lastSync
      ? formatRelativeTime(health.lastSync, now)
      : '尚未同步';

  const mood: BuddyMood = syncing ? 'working' : providerMode === 'live' && !connected ? 'sleepy' : 'happy';
  const backend = config?.backend ?? '';
  const backendText = backendLabel(backend);
  const modelText = config?.model ?? '';
  const latencyLabel = llmTest?.latencyMs !== null && llmTest?.latencyMs !== undefined ? formatLatency(llmTest.latencyMs) : '未测试';
  const wechatReady = Boolean(wechat?.wechatReady ?? health?.wechatReady ?? false);
  const version = hostStatus?.appVersion || '1.9.0';

  // One visual settings entry; the action id also keeps legacy toolbar hooks reachable.
  const settingsActionId: ToolbarActionId = activeView === 'settings' ? 'ai-settings' : 'sync-settings';
  const toolbarActions: ToolbarAction[] = [
    { id: 'sync', label: syncing ? '同步中…' : '立即同步', icon: 'sync', hint: '增量同步微信本地数据库并提取新待办', disabled: syncing },
    { id: 'lookback', label: '补扫 3h', icon: 'lookback', hint: '补扫最近 3 小时群消息', disabled: syncing },
    { id: 'new', label: '新建待办', icon: 'new', hint: '聚焦快速添加输入框' },
    { id: 'tasks', label: '待办视图', icon: 'tasks', hint: '切换到待办工作区', active: activeView === 'tasks' },
    { id: 'chatsearch', label: '查聊天', icon: 'search', hint: '搜索本地微信聊天记录' },
    {
      id: settingsActionId,
      label: '设置',
      icon: 'settings',
      hint: '系统设置',
      active: activeView === 'settings',
    },
    {
      id: 'float',
      label: '置顶浮窗',
      icon: 'float',
      hint: floatVisible ? '隐藏置顶浮窗' : '显示置顶浮窗',
      active: floatVisible,
    },
    {
      id: 'pill',
      label: '边缘悬浮球',
      icon: 'pill',
      hint: pillVisible ? '隐藏边缘悬浮球' : '显示边缘悬浮球',
      active: pillVisible,
    },
  ];

  const handleToolbar = (id: ToolbarActionId): void => {
    switch (id) {
      case 'sync':
        void runSync('incremental');
        break;
      case 'lookback':
        void runSync('rescan', 3);
        break;
      case 'new':
        focusComposer();
        break;
      case 'tasks':
        setActiveView('tasks');
        break;
      case 'chatsearch':
        openChatSearch();
        break;
      case 'settings':
        openSettings('wechat');
        break;
      case 'sync-settings':
        openSettings('wechat');
        break;
      case 'ai-settings':
        openSettings('ai');
        break;
      case 'float':
        void toggleFloat();
        break;
      case 'pill':
        void togglePill();
        break;
      default:
        break;
    }
  };

  const handleBuddyAction = (id: BuddyQuickAction): void => {
    switch (id) {
      case 'tasks':
        setActiveView('tasks');
        break;
      case 'high':
        setActiveView('tasks');
        setQuickView('high');
        break;
      case 'sync':
        void runSync('incremental');
        break;
      case 'settings':
        openSettings('wechat');
        break;
      default:
        break;
    }
  };

  return (
    <div className="qq-app qq-main-app" data-window="main" data-theme-active={theme.manifest.id}>
      <slots.TitleBar
        variant="main"
        title={theme.manifest.windowTitle}
        subtitle="微信待办工作台"
        windowLabel="main"
        onMinimize={() => void windowMinimize('main')}
        onToggleMaximize={() => void windowToggleMaximize('main')}
        onClose={() => void windowCloseOrHide('main')}
      />

      <slots.Toolbar
        actions={toolbarActions}
        onAction={handleToolbar}
        syncing={syncing}
        progressPercent={syncProgress?.percent}
        onOpenPalette={() => setPaletteOpen(true)}
      />

      <div className="qq-main-body">
        <slots.Sidebar
          activeView={activeView}
          settingsSection={settingsSection}
          filter={filter}
          quickViews={quickViews}
          platforms={platforms}
          chatGroups={chatGroups}
          health={health}
          connected={connected}
          mode={providerMode}
          syncing={syncing}
          lastSyncLabel={lastSyncLabel}
          onQuickView={setQuickView}
          onPlatform={(id) => {
            setActiveView('tasks');
            setPlatform(id);
          }}
          onChat={(name) => {
            setActiveView('tasks');
            setChatFilter(name);
          }}
          onOpenSettings={(section) => openSettings(section ?? 'wechat')}
          onOpenTasks={() => setActiveView('tasks')}
          onNewTask={focusComposer}
          onSearch={setSearchQuery}
        />

        <main
          className="qq-workspace"
          aria-label="待办工作区"
          data-view-active={activeView}
          data-view-direction={viewDirection}
        >
          {activeView === 'settings' ? (
            <SettingsTab viewDirection={viewDirection} />
          ) : (
            <TaskWorkspace viewDirection={viewDirection} />
          )}
        </main>

        <slots.BuddyPanel
          mascotName={mascotName}
          level={theme.manifest.visual.buddyLevel}
          bubbleText={bubbleText}
          mood={mood}
          connected={connected}
          mode={providerMode}
          wechatReady={wechatReady}
          decryptedDbs={wechat?.decryptedDbs ?? health?.decryptedDbs ?? 0}
          keysCount={wechat?.keysCount ?? health?.keysCount ?? 0}
          backend={backendText}
          model={modelText}
          latencyLabel={latencyLabel}
          completion={completion}
          stats={stats}
          syncing={syncing}
          onAction={handleBuddyAction}
        />
      </div>

      <slots.StatusBar
        connected={connected}
        mode={providerMode}
        syncing={syncing}
        syncText={syncText}
        clock={`${String(now.getHours()).padStart(2, '0')}:${String(now.getMinutes()).padStart(2, '0')}`}
        version={version}
        themeLabel={theme.manifest.shortName}
      />

      <ToastStack />
      <UndoBar />
      <TaskContextModal />
      {chatSearchPresence.mounted ? (
        <ChatSearchModal
          phase={chatSearchPresence.phase}
          exiting={chatSearchPresence.phase === 'exiting'}
          onTransitionEnd={chatSearchPresence.onTransitionEnd}
        />
      ) : null}
      {palettePresence.mounted ? (
        <CommandPalette
          onClose={() => setPaletteOpen(false)}
          phase={palettePresence.phase}
          exiting={palettePresence.phase === 'exiting'}
          onTransitionEnd={palettePresence.onTransitionEnd}
        />
      ) : null}
      {feedbackManagerOpen ? <FeedbackManagerModal /> : null}
    </div>
  );
}
