import {
  Fragment,
  useCallback,
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type TransitionEvent,
} from 'react';
import { parseCoreError } from '../../api/client';
import { useTopLayerEscape, type PresencePhase } from '../../motion';
import { getActiveProvider } from '../../api/runtime';
import type {
  ChatSearchParams,
  ChatSearchResponse,
  ChatSearchResultItem,
  ContextCardKind,
} from '../../api/types';
import { useAppStore, type ChatHistoryTarget } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';
import { formatDateTime } from '../../utils/format';

export type ChatSearchRange = 'all' | 'today' | '7d' | '30d';

const RANGE_OPTIONS: Array<{ id: ChatSearchRange; label: string }> = [
  { id: 'all', label: '全部' },
  { id: 'today', label: '今天' },
  { id: '7d', label: '近 7 天' },
  { id: '30d', label: '近 30 天' },
];

const CARD_KIND_LABELS: Record<ContextCardKind, string> = {
  link: '链接',
  miniprogram: '小程序',
  forward: '合并转发',
};

const MAX_SNIPPET_LENGTH = 180;

function pad2(value: number): string {
  return String(value).padStart(2, '0');
}

/** Local calendar date key (`YYYY-MM-DD`) used for chat-search range filters. */
export function localDateKey(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`;
}

/**
 * Compute the inclusive local `YYYY-MM-DD` start date for a quick range pill.
 * `今天` starts today; `近 7 天` covers today + 6 prior days; `近 30 天` covers today + 29 prior days.
 */
export function chatSearchRangeStart(range: ChatSearchRange, now: Date = new Date()): string | undefined {
  if (range === 'all') return undefined;
  const daysBack = range === 'today' ? 0 : range === '7d' ? 6 : 29;
  return localDateKey(new Date(now.getFullYear(), now.getMonth(), now.getDate() - daysBack));
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/** Safe React-node keyword highlighting — never builds HTML strings. */
export function highlightChatSearchText(text: string, query: string): ReactNode {
  const needle = query.trim();
  if (!needle || !text) return text;
  const lowerNeedle = needle.toLowerCase();
  const parts = text.split(new RegExp(`(${escapeRegExp(needle)})`, 'gi'));
  if (parts.length <= 1) return text;
  return parts.map((part, index) =>
    part.toLowerCase() === lowerNeedle ? (
      <mark key={`mark-${index}`} className="qq-chatsearch-mark">
        {part}
      </mark>
    ) : (
      <Fragment key={`text-${index}`}>{part}</Fragment>
    ),
  );
}

function formatSearchTime(item: Pick<ChatSearchResultItem, 'time' | 'timeIso'>): string {
  if (item.timeIso) {
    const parsed = new Date(item.timeIso);
    if (!Number.isNaN(parsed.getTime())) return formatDateTime(parsed);
  }
  if (typeof item.time === 'number' && Number.isFinite(item.time)) {
    const ms = item.time < 1e12 ? item.time * 1000 : item.time;
    const parsed = new Date(ms);
    if (!Number.isNaN(parsed.getTime())) return formatDateTime(parsed);
  }
  return '';
}

function snippetOf(item: ChatSearchResultItem): string {
  const content = item.content.trim();
  if (content) {
    return content.length > MAX_SNIPPET_LENGTH ? `${content.slice(0, MAX_SNIPPET_LENGTH)}…` : content;
  }
  if (item.attachment?.fileName) return `[文件] ${item.attachment.fileName}`;
  if (item.card?.title) return item.card.title;
  if (item.quote?.referContent) return item.quote.referContent;
  return '[空消息]';
}

interface ResultBadge {
  kind: 'image' | 'quote' | 'file' | 'card';
  label: string;
}

function resultBadges(item: ChatSearchResultItem): ResultBadge[] {
  const badges: ResultBadge[] = [];
  if (item.imageId || item.msgType === 3) badges.push({ kind: 'image', label: '图片' });
  if (item.quote) badges.push({ kind: 'quote', label: '引用' });
  if (item.attachment) {
    const fileName = item.attachment.fileName.trim();
    badges.push({ kind: 'file', label: fileName ? `文件 · ${fileName}` : '文件' });
  }
  if (item.card) {
    badges.push({ kind: 'card', label: CARD_KIND_LABELS[item.card.kind] ?? '卡片' });
  }
  return badges;
}

type SearchState =
  | { status: 'idle' }
  | { status: 'loading' }
  | { status: 'ready'; response: ChatSearchResponse; keyword: string }
  | { status: 'error'; message: string };

/**
 * Retro QQ 2007 read-only「查聊天」modal: searches local decrypted WeChat
 * transcripts and opens a task-style context transcript anchored at a result.
 * Strictly read-only — zero reply/send controls and zero links.
 */
export interface ChatSearchModalProps {
  /** Optional presence phase supplied by the parent presence owner. */
  phase?: PresencePhase;
  /** True while the modal is playing its exit transition. */
  exiting?: boolean;
  onTransitionEnd?: (event: TransitionEvent<HTMLElement>) => void;
}

export function ChatSearchModal({ phase, exiting: exitingProp, onTransitionEnd }: ChatSearchModalProps = {}) {
  const open = useAppStore((state) => state.chatSearchOpen);
  const closeChatSearch = useAppStore((state) => state.closeChatSearch);
  const openChatHistory = useAppStore((state) => state.openChatHistory);

  const exiting = exitingProp ?? phase === 'exiting';
  const active = open && !exiting;

  const [keyword, setKeyword] = useState('');
  const [talkerInput, setTalkerInput] = useState('');
  const [range, setRange] = useState<ChatSearchRange>('all');
  const [state, setState] = useState<SearchState>({ status: 'idle' });

  const requestSeqRef = useRef(0);
  const keywordComposingRef = useRef(false);
  const talkerComposingRef = useRef(false);
  const keywordInputRef = useRef<HTMLInputElement | null>(null);
  const rootRef = useRef<HTMLDivElement | null>(null);

  // Closing must invalidate in-flight searches synchronously, before any late
  // promise continuation can mutate closed or reopened state.
  const previousActiveRef = useRef(active);
  if (previousActiveRef.current && !active) requestSeqRef.current += 1;
  previousActiveRef.current = active;

  // Restore focus to the opener as soon as the modal begins exiting.
  const returnFocusRef = useRef<HTMLElement | null>(null);
  const wasActiveRef = useRef(false);
  if (active && !wasActiveRef.current) {
    returnFocusRef.current =
      typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
  }
  wasActiveRef.current = active;

  const restoreFocus = (): void => {
    const previous = returnFocusRef.current;
    returnFocusRef.current = null;
    if (!previous || !previous.isConnected || typeof previous.focus !== 'function') return;
    const root = rootRef.current;
    const current = typeof document !== 'undefined' ? document.activeElement : null;
    const focusInside = Boolean(root && current && root.contains(current));
    const focusOnBody = !current || current === document.body || current === document.documentElement;
    // Never steal focus when an opened dialog (e.g. context history) already took over.
    if (!focusInside && !focusOnBody) return;
    try {
      previous.focus();
    } catch {
      // non-layout test environments may not implement focus cleanly
    }
  };

  useEffect(() => {
    if (active) keywordInputRef.current?.focus();
  }, [active]);

  useEffect(() => {
    if (!active) restoreFocus();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active]);

  useEffect(() => {
    // Invalidate any in-flight search when closing or exiting so late results
    // never mutate closed or reopened state.
    if (!active) requestSeqRef.current += 1;
  }, [active]);

  useEffect(
    () => () => {
      // Invalidate any in-flight search when the modal unmounts.
      requestSeqRef.current += 1;
      restoreFocus();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  );

  // Top-layer Escape with the triple IME guard; disabled while exiting so the
  // layer underneath becomes reachable immediately.
  useTopLayerEscape(active, closeChatSearch, () => keywordComposingRef.current || talkerComposingRef.current);

  const runSearch = useCallback(async (targetRange: ChatSearchRange = range): Promise<void> => {
    if (!open || exiting) return;
    requestSeqRef.current += 1;
    const requestId = requestSeqRef.current;
    const q = keyword.trim();
    const talker = talkerInput.trim();
    const start = chatSearchRangeStart(targetRange);
    const params: ChatSearchParams = { limit: 50 };
    if (q) params.q = q;
    if (talker) params.talker = talker;
    if (start) params.start = start;
    setState({ status: 'loading' });
    try {
      const response = await getActiveProvider().client.searchChat(params);
      if (requestSeqRef.current !== requestId) return;
      setState({ status: 'ready', response, keyword: q });
    } catch (error) {
      if (requestSeqRef.current !== requestId) return;
      setState({ status: 'error', message: parseCoreError(error).message });
    }
  }, [keyword, talkerInput, range, open, exiting]);

  const handleRangeChange = (next: ChatSearchRange): void => {
    setRange(next);
    if (keyword.trim() || talkerInput.trim()) void runSearch(next);
  };

  const handleKeywordKeyDown = (event: KeyboardEvent<HTMLInputElement>): void => {
    if (!active || keywordComposingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === 'Enter') {
      event.preventDefault();
      void runSearch();
    }
  };

  const handleTalkerKeyDown = (event: KeyboardEvent<HTMLInputElement>): void => {
    if (!active || talkerComposingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === 'Enter') {
      event.preventDefault();
      void runSearch();
    }
  };

  const handleViewContext = (item: ChatSearchResultItem): void => {
    const target: ChatHistoryTarget = {
      talker: item.talker,
      talkerName: item.talkerName || '微信会话',
      anchorSeq: item.seq,
      title: '聊天记录上下文',
    };
    openChatHistory(target);
  };

  if (!open && !exiting) return null;

  const loading = state.status === 'loading';

  const closeOnBackdrop = (event: MouseEvent<HTMLDivElement>): void => {
    if (exiting) return;
    if (event.target === event.currentTarget) closeChatSearch();
  };

  return (
    <div
      ref={rootRef}
      className="qq-chatsearch-backdrop"
      data-phase={phase}
      inert={exiting || undefined}
      aria-hidden={exiting || undefined}
      onTransitionEnd={onTransitionEnd}
      onMouseDown={closeOnBackdrop}
    >
      <div
        className="qq-chatsearch-modal"
        data-phase={phase}
        role="dialog"
        aria-modal="true"
        aria-label="查聊天"
        inert={exiting || undefined}
        aria-hidden={exiting || undefined}
        onTransitionEnd={onTransitionEnd}
        onMouseDown={(event) => event.stopPropagation()}
      >
        <header className="qq-chatsearch__titlebar">
          <span className="qq-chatsearch__title-icon" aria-hidden="true">
            <Glyph name="search" size={14} />
          </span>
          <span className="qq-chatsearch__title">查聊天</span>
          <button
            type="button"
            className="qq-context-modal__close"
            aria-label="关闭查聊天窗口"
            title="关闭 (Esc)"
            disabled={exiting}
            onClick={closeChatSearch}
          >
            <Glyph name="close" size={11} />
          </button>
        </header>

        <div className="qq-chatsearch__filters">
          <div className="qq-chatsearch__filter-row">
            <div className="qq-chatsearch__field qq-chatsearch__field--keyword">
              <label className="qq-chatsearch__field-label" htmlFor="qq-chatsearch-keyword">
                关键词
              </label>
              <input
                ref={keywordInputRef}
                id="qq-chatsearch-keyword"
                className="qq-input qq-chatsearch__input"
                type="text"
                value={keyword}
                onChange={(event) => setKeyword(event.target.value)}
                onKeyDown={handleKeywordKeyDown}
                onCompositionStart={() => {
                  keywordComposingRef.current = true;
                }}
                onCompositionEnd={() => {
                  keywordComposingRef.current = false;
                }}
                placeholder="聊天关键词，如：验收 / 开题 / 团建"
                aria-label="搜索聊天关键词"
                maxLength={100}
                autoComplete="off"
                spellCheck={false}
              />
            </div>
            <div className="qq-chatsearch__field">
              <label className="qq-chatsearch__field-label" htmlFor="qq-chatsearch-talker">
                会话
              </label>
              <input
                id="qq-chatsearch-talker"
                className="qq-input qq-chatsearch__input"
                type="text"
                value={talkerInput}
                onChange={(event) => setTalkerInput(event.target.value)}
                onKeyDown={handleTalkerKeyDown}
                onCompositionStart={() => {
                  talkerComposingRef.current = true;
                }}
                onCompositionEnd={() => {
                  talkerComposingRef.current = false;
                }}
                placeholder="群名或联系人（可选）"
                aria-label="限定群聊或联系人"
                maxLength={100}
                autoComplete="off"
                spellCheck={false}
              />
            </div>
            <button
              type="button"
              className="qq-btn qq-btn--primary qq-btn--sm qq-chatsearch__submit"
              disabled={loading}
              onClick={() => void runSearch()}
            >
              <Glyph name={loading ? 'sync' : 'search'} size={13} className={loading ? 'qq-spin' : undefined} />
              <span>搜索</span>
            </button>
          </div>
          <div className="qq-chatsearch__ranges" role="group" aria-label="时间范围">
            <span className="qq-chatsearch__range-label">时间范围</span>
            {RANGE_OPTIONS.map((option) => {
              const active = range === option.id;
              return (
                <button
                  key={option.id}
                  type="button"
                  className={`qq-chatsearch__pill${active ? ' is-active' : ''}`}
                  aria-pressed={active}
                  onClick={() => handleRangeChange(option.id)}
                >
                  {option.label}
                </button>
              );
            })}
          </div>
        </div>

        <div className="qq-chatsearch__body" role="region" aria-label="聊天检索结果">
          {state.status === 'idle' ? (
            <div className="qq-chatsearch-state" role="status">
              <Glyph name="search" size={24} />
              <p className="qq-chatsearch-state__title">输入关键词或会话开始搜索</p>
            </div>
          ) : null}

          {state.status === 'loading' ? (
            <div className="qq-chatsearch-state qq-chatsearch-state--loading" role="status" aria-live="polite">
              <Glyph name="sync" size={22} className="qq-spin" />
              <p className="qq-chatsearch-state__title">正在检索聊天记录…</p>
              <div className="qq-chatsearch-skeleton" aria-hidden="true">
                <div className="qq-skeleton" style={{ height: 14, width: '82%' }} />
                <div className="qq-skeleton" style={{ height: 14, width: '64%' }} />
                <div className="qq-skeleton" style={{ height: 14, width: '74%' }} />
              </div>
            </div>
          ) : null}

          {state.status === 'error' ? (
            <div className="qq-chatsearch-state qq-chatsearch-state--error" role="alert">
              <Glyph name="expired" size={24} />
              <p className="qq-chatsearch-state__title">检索失败</p>
              <p className="qq-chatsearch-state__hint">{state.message}</p>
              <button type="button" className="qq-btn qq-btn--sm" onClick={() => void runSearch()}>
                <Glyph name="refresh" size={12} />
                <span>重试</span>
              </button>
            </div>
          ) : null}

          {state.status === 'ready' && !state.response.available ? (
            <div className="qq-chatsearch-state" role="status">
              <Glyph name="lock" size={24} />
              <p className="qq-chatsearch-state__title">暂不可检索聊天记录</p>
              <p className="qq-chatsearch-state__hint">
                {state.response.reason || '请先在「设置 → 微信数据」完成解密。'}
              </p>
            </div>
          ) : null}

          {state.status === 'ready' && state.response.available && state.response.results.length === 0 ? (
            <div className="qq-chatsearch-state" role="status">
              <Glyph name="chat" size={24} />
              <p className="qq-chatsearch-state__title">没有找到匹配的聊天记录</p>
              <p className="qq-chatsearch-state__hint">换个关键词或放宽时间范围试试。</p>
            </div>
          ) : null}

          {state.status === 'ready' && state.response.available && state.response.results.length > 0 ? (
            <>
              <div className="qq-chatsearch__summary">
                <span>共匹配 {state.response.totalMatched} 条</span>
                {state.response.truncated ? (
                  <span className="qq-chatsearch__summary-truncated">
                    已展示前 {state.response.results.length} 条，可缩小范围
                  </span>
                ) : null}
              </div>
              <ul className="qq-chatsearch__list" aria-label="聊天检索结果">
                {state.response.results.map((item, index) => {
                  const senderLabel =
                    item.senderName || item.sender || (item.isSelf ? '我' : '未知成员');
                  const timeLabel = formatSearchTime(item);
                  const badges = resultBadges(item);
                  const talkerName = item.talkerName || '微信会话';
                  return (
                    <li
                      key={`${item.talker}-${item.seq}-${index}`}
                      className="qq-chatsearch-item"
                      data-chat-result="true"
                      data-talker={item.talker}
                      data-seq={item.seq}
                      data-is-group={item.isGroup ? 'true' : 'false'}
                    >
                      <div className="qq-chatsearch-item__head">
                        <span className="qq-chatsearch-item__kind">{item.isGroup ? '群聊' : '私聊'}</span>
                        <span className="qq-chatsearch-item__talker" title={talkerName}>
                          {talkerName}
                        </span>
                        <span className="qq-chatsearch-item__sep" aria-hidden="true">
                          ·
                        </span>
                        <span
                          className="qq-chatsearch-item__sender"
                          title={item.senderName || item.sender || senderLabel}
                        >
                          {senderLabel}
                        </span>
                        {timeLabel ? (
                          <>
                            <span className="qq-chatsearch-item__sep" aria-hidden="true">
                              ·
                            </span>
                            <span className="qq-chatsearch-item__time">{timeLabel}</span>
                          </>
                        ) : null}
                        <button
                          type="button"
                          className="qq-btn qq-btn--ghost qq-btn--sm qq-chatsearch-item__ctx"
                          title={`查看 ${talkerName} 的聊天上下文`}
                          onClick={() => handleViewContext(item)}
                        >
                          <Glyph name="chat" size={12} />
                          <span>查看上下文</span>
                        </button>
                      </div>
                      <p className="qq-chatsearch-item__content">
                        {highlightChatSearchText(snippetOf(item), state.keyword)}
                      </p>
                      {badges.length > 0 ? (
                        <div className="qq-chatsearch-item__badges">
                          {badges.map((badge) => (
                            <span
                              key={`${badge.kind}:${badge.label}`}
                              className={`qq-chatsearch-badge qq-chatsearch-badge--${badge.kind}`}
                              title={badge.label}
                            >
                              {badge.label}
                            </span>
                          ))}
                        </div>
                      ) : null}
                    </li>
                  );
                })}
              </ul>
            </>
          ) : null}
        </div>

        <footer className="qq-chatsearch__foot">
          <button type="button" className="qq-btn qq-btn--sm" disabled={exiting} onClick={closeChatSearch}>
            关闭
          </button>
        </footer>
      </div>
    </div>
  );
}

export default ChatSearchModal;
