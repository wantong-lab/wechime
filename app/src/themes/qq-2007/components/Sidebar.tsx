import { useEffect, useRef, useState, type ReactNode } from 'react';
import type { TaskPlatform } from '../../../api/types';
import { Collapsible } from '../../../motion';
import type { ChatGroupItem, SidebarProps } from '../../types';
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
        <Glyph name="chevron-down" size={11} className={`qq-group__caret qq-chevron${open ? ' is-open' : ''}`} />
      </button>
      <Collapsible open={open} exitMs={180}>
        <div className="qq-group__body">{children}</div>
      </Collapsible>
    </section>
  );
}

/** QQ 2007 collapsible group drawer: quick views, source groups, system settings entry. */
export function QQ2007Sidebar({
  activeView,
  filter,
  quickViews,
  platforms,
  chatGroups,
  health,
  connected,
  mode,
  syncing,
  lastSyncLabel,
  onQuickView,
  onPlatform,
  onChat,
  onOpenSettings,
  onOpenTasks,
  onNewTask: _onNewTask,
  onSearch,
}: SidebarProps) {
  const [open, setOpen] = useState(true);
  const [showAllChats, setShowAllChats] = useState(false);
  const [hasBottomOverflow, setHasBottomOverflow] = useState(false);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const primaryChats = chatGroups.slice(0, 4);
  const extraChats = chatGroups.slice(4);

  useEffect(() => {
    if (!open) return;
    const el = scrollRef.current;
    if (!el) return;
    const update = (): void => {
      const next = el.scrollHeight - el.scrollTop - el.clientHeight > 2;
      setHasBottomOverflow((prev) => (prev === next ? prev : next));
    };
    update();
    el.addEventListener('scroll', update, { passive: true });
    window.addEventListener('resize', update);
    let observer: ResizeObserver | null = null;
    if (typeof ResizeObserver === 'function') {
      observer = new ResizeObserver(() => update());
      observer.observe(el);
      for (const child of Array.from(el.children)) observer.observe(child);
    }
    return () => {
      el.removeEventListener('scroll', update);
      window.removeEventListener('resize', update);
      observer?.disconnect();
    };
  }, [open, chatGroups.length, showAllChats]);

  const renderChat = (chat: ChatGroupItem) => {
    const itemKey = chat.key ?? chat.name;
    const active = (filter.chat === itemKey || filter.chat === chat.name) && filter.platform === 'wechat';
    return (
      <button
        key={itemKey}
        type="button"
        className={`qq-group__row qq-group__row--chat${active ? ' is-active' : ''}`}
        onClick={() => onChat(active ? null : itemKey)}
        title={`${chat.name} · 待办 ${chat.count} / 共 ${chat.total}`}
        data-chat={chat.name}
        data-chat-key={itemKey}
      >
        <span className="qq-chat-dot" aria-hidden="true" />
        <span className="qq-group__label qq-group__label--truncate">{chat.name}</span>
        <span className="qq-group__count">{chat.count}</span>
      </button>
    );
  };

  const presenceLabel = mode === 'mock' ? '预览' : connected ? '在线' : '离线';
  const presenceText =
    mode === 'mock' ? '离线预览 · Mock 数据' : connected ? '在线 · 本地微信' : '离线 · 等待核心服务';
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
        <button type="button" className="qq-sidebar__rail-btn" title="系统设置" onClick={() => onOpenSettings()}>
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

      <div
        className="qq-sidebar__scroll"
        ref={scrollRef}
        data-scroll-bottom-fade={hasBottomOverflow ? 'true' : undefined}
      >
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
          {primaryChats.map(renderChat)}
          {extraChats.length > 0 ? (
            <Collapsible open={showAllChats} exitMs={180}>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 1 }}>{extraChats.map(renderChat)}</div>
            </Collapsible>
          ) : null}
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

        <section className="qq-group qq-group--settings">
          <button
            type="button"
            className={`qq-group__row qq-sidebar__settings-entry${activeView === 'settings' ? ' is-active' : ''}`}
            onClick={() => onOpenSettings()}
            data-settings-nav="settings"
            aria-current={activeView === 'settings' ? 'true' : undefined}
          >
            <Glyph name="settings" size={14} className="qq-group__row-icon" />
            <span className="qq-group__label">系统设置</span>
            <Glyph name="chevron-right" size={10} className="qq-group__row-tail" />
          </button>
        </section>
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
