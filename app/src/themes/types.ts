import type { ComponentType, ReactNode } from 'react';
import type { HealthResponse, QuickView, TaskPlatform, TaskStats } from '../api/types';
import type { ActiveView, SettingsSection } from '../stores/appStore';
import type { TaskFilter } from '../utils/tasks';

/* ------------------------------------------------------------------ */
/* Shell chrome slot props (business shell -> theme presentational)    */
/* ------------------------------------------------------------------ */

export interface TitleBarProps {
  variant: 'main' | 'float';
  title: string;
  subtitle?: string;
  windowLabel: 'main' | 'float';
  pinned?: boolean;
  onMinimize: () => void;
  onToggleMaximize: () => void;
  onClose: () => void;
  onTogglePin?: () => void;
  onOpenMain?: () => void;
  onCollapse?: () => void;
}

export type ToolbarActionId =
  | 'sync'
  | 'lookback'
  | 'new'
  | 'tasks'
  | 'chatsearch'
  | 'settings'
  | 'sync-settings'
  | 'ai-settings'
  | 'float'
  | 'pill';

export interface ToolbarAction {
  id: ToolbarActionId;
  label: string;
  icon: string;
  hint: string;
  active?: boolean;
  disabled?: boolean;
}

export interface ToolbarProps {
  actions: ToolbarAction[];
  onAction: (id: ToolbarActionId) => void;
  syncing: boolean;
  progressPercent?: number;
  /** Opens the Retro QQ 2007 Cmd+K command palette (MainWindow only). */
  onOpenPalette?: () => void;
}

export interface QuickViewItem {
  id: QuickView;
  label: string;
  count: number;
  icon: string;
  tone?: 'danger' | 'warn' | 'default';
}

export interface PlatformItem {
  id: 'all' | TaskPlatform;
  label: string;
  count: number;
  icon: string;
}

export interface ChatGroupItem {
  /** Stable filter key (`id:<account>:<chatId>` or `name:<chatName>`); falls back to `name`. */
  key?: string;
  name: string;
  count: number;
  total: number;
}

export interface SidebarProps {
  activeView: ActiveView;
  settingsSection?: SettingsSection;
  filter: TaskFilter;
  quickViews: QuickViewItem[];
  platforms: PlatformItem[];
  chatGroups: ChatGroupItem[];
  health: HealthResponse | null;
  connected: boolean;
  mode: 'live' | 'mock';
  syncing: boolean;
  lastSyncLabel: string;
  onQuickView: (id: QuickView) => void;
  onPlatform: (id: 'all' | TaskPlatform) => void;
  onChat: (name: string | null) => void;
  onOpenSettings: (section?: SettingsSection) => void;
  onOpenTasks: () => void;
  onNewTask: () => void;
  onSearch: (q: string) => void;
}

export type BuddyMood = 'happy' | 'working' | 'sleepy';

export type BuddyQuickAction = 'tasks' | 'high' | 'sync' | 'settings';

export interface BuddyPanelProps {
  mascotName: string;
  level: string;
  bubbleText: string;
  mood: BuddyMood;
  connected: boolean;
  mode: 'live' | 'mock';
  wechatReady: boolean;
  decryptedDbs: number;
  keysCount: number;
  backend: string;
  model: string;
  latencyLabel: string;
  completion: number;
  stats: TaskStats;
  syncing: boolean;
  onAction: (id: BuddyQuickAction) => void;
}

export interface StatusBarProps {
  connected: boolean;
  mode: 'live' | 'mock';
  syncing: boolean;
  syncText: string;
  clock: string;
  version: string;
  themeLabel: string;
}

export interface PillProps {
  todoCount: number;
  connected: boolean;
  syncing: boolean;
  mode: 'live' | 'mock';
  onRestore: () => void;
  onOpenMain: () => void;
}

export interface MascotProps {
  size?: number;
  mood?: BuddyMood;
  className?: string;
}

export interface EmblemProps {
  size?: number;
  className?: string;
}

export interface FloatChromeProps {
  children: ReactNode;
  opacity?: number;
  zoom?: number;
}

export interface TitleBarSlotConfig {
  surface: string;
  height: number;
  emblem: string;
  controls: string[];
}

export interface ThemeManifest {
  id: string;
  name: string;
  shortName: string;
  version: string;
  description: string;
  appearance: 'light' | 'dark';
  accent: string;
  windowTitle: string;
  slots: {
    titleBar: TitleBarSlotConfig;
    toolbar: { surface: string; height: number };
    sidebar: { surface: string; width: number; groups: string[] };
    workspace: { surface: string; frame: string };
    buddy: { surface: string; width: number; name: string; level: string };
    statusBar: { surface: string; height: number; left: string[]; right: string[] };
    float: { surface: string; width: number; height: number };
    pill: { surface: string; width: number; height: number };
  };
  visual: {
    titlebarGradient: string[];
    toolbarGradient: string[];
    frameColor: string;
    sidebarBg: string;
    buddyName: string;
    buddyLevel: string;
    mascot: string;
    motd: string[];
  };
}

export interface ThemeSlots {
  TitleBar: ComponentType<TitleBarProps>;
  Toolbar: ComponentType<ToolbarProps>;
  Sidebar: ComponentType<SidebarProps>;
  BuddyPanel: ComponentType<BuddyPanelProps>;
  StatusBar: ComponentType<StatusBarProps>;
  FloatChrome: ComponentType<FloatChromeProps>;
  Pill: ComponentType<PillProps>;
  Mascot: ComponentType<MascotProps>;
  Emblem: ComponentType<EmblemProps>;
}

export interface Theme {
  manifest: ThemeManifest;
  slots: ThemeSlots;
  tokensCss: string;
  skinCss: string;
}
