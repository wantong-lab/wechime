import { useState, type ReactNode } from 'react';
import type { TaskPlatform } from '../../../api/types';
import type { SidebarProps } from '../../types';
import { EmblemIcon, Glyph, type GlyphName } from '../icons';

interface GroupProps {
  title: string;
  icon: GlyphName;
  badge?: string;
  defaultOpen?: boolean;
  children: ReactNode;
}

function CollapsibleGroup({ title, icon, badge, defaultOpen = true, children }: GroupProps) {
  const [open, setOpen] = useState(defaultOpen);
  return (
    <section className={`qq-group${open ? '' : ' is-collapsed'}`}>
      <button
        type="button"
        className="qq-group__header"
        onClick={() => setOpen((value) => !value)}
        aria-expanded={open}
      >
        <Glyph name={icon} size={13} className="qq-group__icon" />
        <span className="qq-group__title">{title}</span>
        {badge ? <span className="qq-group__badge">{badge}</span> : null}
        <Glyph name={open ? 'chevron-down' : 'chevron-right'} size={11} className="qq-group__caret" />
      </button>
      {open ? <div className="qq-group__body">{children}</div> : null}
    </section>
  );
}

/** QQ 2007 collapsible group drawer: quick views, source groups, system settings. */
export function QQ2007Sidebar({
  activeView,
  settingsSection = 'wechat',
  filter,
  quickViews,
  platforms,
  chatGroups,
  health,
  connected,
  mode,
  syncing,
  lastSyncLabel,
  floatVisible,
  pillVisible,
  onQuickView,
  onPlatform,
  onChat,
  onOpenSettings,
  onOpenTasks,
  onNewTask: _onNewTask,
  onOpenFloat,
  onOpenPill,
  onSearch,
}: SidebarProps) {
  const [open, setOpen] = useState(true);
  const [showAllChats, setShowAllChats] = useState(false);
  const visibleChats = showAllChats ? chatGroups : chatGroups.slice(0, 4);

  const presenceLabel = mode === 'mock' ? '预览' : connected ? '在线' : '离线';
  const presenceText =
    mode === 'mock' ? '离线预览 · Mock 数据' : connected ? '在线 · 微信 4.x 本地 db' : '离线 · 等待核心服务';
  const presenceClass = connected && mode === 'live' ? 'is-online' : mode === 'mock' ? 'is-mock' : 'is-offline';

  if (!open) {
    return (
      <aside className="qq-sidebar is-rail" aria-label="侧边导航（收起）">
        <button type="button" className="qq-sidebar__rail-toggle" title="展开侧栏" onClick={() => setOpen(true)}>
          <EmblemIcon size={20} />
          <Glyph name="chevron-right" size={10} />
        </button>
        <div className="qq-sidebar__rail-dot-row">
          <span className={`qq-presence-dot ${presenceClass}`} title={presenceText} />
        </div>
        <button type="button" className="qq-sidebar__rail-btn" title="待办工作台" onClick={onOpenTasks}>
          <Glyph name="tasks" size={16} />
        </button>
        <button type="button" className="qq-sidebar__rail-btn" title="微信数据" onClick={() => onOpenSettings('wechat')}>
          <Glyph name="database" size={16} />
        </button>
        <button type="button" className="qq-sidebar__rail-btn" title="AI 引擎" onClick={() => onOpenSettings('ai')}>
          <Glyph name="bot" size={16} />
        </button>
        <button type="button" className="qq-sidebar__rail-btn" title="同步与提醒" onClick={() => onOpenSettings('sync')}>
          <Glyph name="settings" size={16} />
        </button>
      </aside>
    );
  }

  return (
    <aside className="qq-sidebar" aria-label="侧边导航">
      <div className="qq-sidebar__brand" data-tauri-drag-region>
        <span className="qq-sidebar__brand-emblem">
          <EmblemIcon size={17} />
        </span>
        <span className="qq-sidebar__brand-name">待办小蓝</span>
        <span className="qq-sidebar__brand-sub">QQ 2007</span>
        <button type="button" className="qq-sidebar__collapse" title="收起侧栏" aria-label="收起侧栏" onClick={() => setOpen(false)}>
          <Glyph name="chevron-down" size={12} />
        </button>
      </div>

      <div className="qq-sidebar__scroll">
        <CollapsibleGroup title="快捷视图" icon="star" badge={String(quickViews.find((q) => q.id === 'all')?.count ?? 0)}>
          {quickViews.map((item) => {
            const active = activeView === 'tasks' && filter.quickView === item.id;
            return (
              <button
                key={item.id}
                type="button"
                className={`qq-group__row${active ? ' is-active' : ''}${item.tone ? ` tone-${item.tone}` : ''}`}
                onClick={() => onQuickView(item.id)}
                data-quickview={item.id}
                aria-current={active ? 'true' : undefined}
              >
                <Glyph name={item.icon as GlyphName} size={14} className="qq-group__row-icon" />
                <span className="qq-group__label">{item.label}</span>
                <span className="qq-group__count">{item.count}</span>
              </button>
            );
          })}
        </CollapsibleGroup>

        <CollapsibleGroup title="来源分组" icon="folder">
          {platforms.map((item) => {
            const active =
              activeView === 'tasks' &&
              filter.platform === item.id &&
              (item.id !== 'wechat' || !filter.chat) &&
              (item.id !== 'all' || !filter.chat);
            return (
              <button
                key={item.id}
                type="button"
                className={`qq-group__row${active ? ' is-active' : ''}`}
                onClick={() => onPlatform(item.id as 'all' | TaskPlatform)}
                data-platform={item.id}
              >
                <Glyph name={item.icon as GlyphName} size={14} className={`qq-group__row-icon platform-${item.id}`} />
                <span className="qq-group__label">{item.label}</span>
                <span className="qq-group__count">{item.count}</span>
              </button>
            );
          })}
          {chatGroups.length > 0 ? (
            <div className="qq-group__subhead">
              <span>微信群聊</span>
              <span className="qq-group__subhead-line" />
            </div>
          ) : null}
          {visibleChats.map((chat) => {
            const active = filter.chat === chat.name && filter.platform === 'wechat';
            return (
              <button
                key={chat.name}
                type="button"
                className={`qq-group__row qq-group__row--chat${active ? ' is-active' : ''}`}
                onClick={() => onChat(active ? null : chat.name)}
                title={`${chat.name} · 待办 ${chat.count} / 共 ${chat.total}`}
                data-chat={chat.name}
              >
                <span className="qq-chat-dot" aria-hidden="true" />
                <span className="qq-group__label qq-group__label--truncate">{chat.name}</span>
                <span className="qq-group__count">{chat.count}</span>
              </button>
            );
          })}
          {chatGroups.length > 4 ? (
            <button
              type="button"
              className="qq-group__row qq-group__row--more"
              onClick={() => setShowAllChats((value) => !value)}
              aria-expanded={showAllChats}
            >
              {showAllChats ? '收起群聊' : `展开其余 ${chatGroups.length - 4} 个群聊`}
            </button>
          ) : null}
        </CollapsibleGroup>

        <CollapsibleGroup title="系统设置" icon="settings">
          <button
            type="button"
            className={`qq-group__row${activeView === 'settings' && settingsSection === 'wechat' ? ' is-active' : ''}`}
            onClick={() => onOpenSettings('wechat')}
            data-settings-nav="wechat"
          >
            <Glyph name="database" size={14} className="qq-group__row-icon" />
            <span className="qq-group__label">微信数据</span>
            <Glyph name="chevron-right" size={10} className="qq-group__row-tail" />
          </button>
          <button
            type="button"
            className={`qq-group__row${activeView === 'settings' && settingsSection === 'ai' ? ' is-active' : ''}`}
            onClick={() => onOpenSettings('ai')}
            data-settings-nav="ai"
          >
            <Glyph name="bot" size={14} className="qq-group__row-icon" />
            <span className="qq-group__label">AI 引擎</span>
            <Glyph name="chevron-right" size={10} className="qq-group__row-tail" />
          </button>
          <button
            type="button"
            className={`qq-group__row${activeView === 'settings' && settingsSection === 'sync' ? ' is-active' : ''}`}
            onClick={() => onOpenSettings('sync')}
            data-settings-nav="sync"
          >
            <Glyph name="sync" size={14} className="qq-group__row-icon" />
            <span className="qq-group__label">同步与提醒</span>
            <Glyph name="chevron-right" size={10} className="qq-group__row-tail" />
          </button>
          <button
            type="button"
            className={`qq-group__row${activeView === 'settings' && settingsSection === 'system' ? ' is-active' : ''}`}
            onClick={() => onOpenSettings('system')}
            data-settings-nav="system"
          >
            <Glyph name="shield" size={14} className="qq-group__row-icon" />
            <span className="qq-group__label">系统与环境</span>
            <Glyph name="chevron-right" size={10} className="qq-group__row-tail" />
          </button>
          <button type="button" className={`qq-group__row${floatVisible ? ' is-on' : ''}`} onClick={onOpenFloat}>
            <Glyph name="float" size={14} className="qq-group__row-icon" />
            <span className="qq-group__label">置顶浮窗</span>
            <span className={`qq-mini-tag${floatVisible ? ' is-on' : ''}`}>{floatVisible ? '已显示' : '打开'}</span>
          </button>
          <button type="button" className={`qq-group__row${pillVisible ? ' is-on' : ''}`} onClick={onOpenPill}>
            <Glyph name="pill" size={14} className="qq-group__row-icon" />
            <span className="qq-group__label">边缘悬浮球</span>
            <span className={`qq-mini-tag${pillVisible ? ' is-on' : ''}`}>{pillVisible ? '已显示' : '打开'}</span>
          </button>
        </CollapsibleGroup>
      </div>

      <div className="qq-sidebar__bottom">
        <div className="qq-presence" title={presenceText}>
          <span className="qq-presence__avatar">
            <EmblemIcon size={24} />
            <span className={`qq-presence-dot ${presenceClass}`} />
          </span>
          <span className="qq-presence__text">
            <span className="qq-presence__line">
              <strong>待办小蓝</strong>
              <span className={`qq-presence__status ${presenceClass}`}>{presenceLabel}</span>
            </span>
            <span className="qq-presence__sub">{presenceText}</span>
            <span className="qq-presence__sub qq-presence__sub--sync">
              {syncing ? '正在同步…' : `上次同步 ${lastSyncLabel}`}
              {health?.decryptedDbs ? ` · DB ${health.decryptedDbs}` : ''}
            </span>
          </span>
        </div>
        <label className="qq-search">
          <Glyph name="search" size={14} className="qq-search__icon" />
          <input
            type="search"
            className="qq-search__input"
            placeholder="搜索待办、群名…"
            value={filter.q}
            onChange={(event) => onSearch(event.target.value)}
            aria-label="搜索待办"
            spellCheck={false}
          />
        </label>
      </div>
    </aside>
  );
}
