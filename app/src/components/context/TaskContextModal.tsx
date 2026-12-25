import { useCallback, useEffect, useRef, useState, type MouseEvent } from 'react';
import { parseCoreError, type CoreClient } from '../../api/client';
import type {
  ChatHistoryResponse,
  ContextAttachment,
  ContextCard,
  ContextCardKind,
  ContextQuote,
  Task,
  TaskContextMessage,
  TaskContextResponse,
  WechatImage,
} from '../../api/types';
import { getActiveProvider } from '../../api/runtime';
import { usePresence, useTopLayerEscape } from '../../motion';
import { useAppStore, type ChatHistoryTarget } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';
import { formatContextTime } from '../../utils/format';

type ContextData = TaskContextResponse | ChatHistoryResponse;

type LoadState =
  | { status: 'loading'; context: null; error: null }
  | { status: 'ready'; context: ContextData; error: null }
  | { status: 'error'; context: null; error: string };

export interface CachedWechatImage {
  ok: boolean;
  id: string;
  format: string;
  mime: string;
  size: number;
  encryption: string;
  /** Validated data URL only — the raw base64 payload is never retained twice. */
  dataUrl: string;
}

interface LightboxState {
  image: CachedWechatImage;
  dataUrl: string;
  senderName: string;
}

type ImageLoadState =
  | { status: 'loading' }
  | { status: 'ready'; image: CachedWechatImage; dataUrl: string }
  | { status: 'error'; message: string };

export const WECHAT_IMAGE_CACHE_MAX_ENTRIES = 24;
export const WECHAT_IMAGE_CACHE_MAX_BYTES = 24 * 1024 * 1024;

interface WechatImageCacheState {
  /** Map insertion order is the LRU order: oldest first, most-recent last. */
  entries: Map<string, CachedWechatImage>;
  bytes: number;
}

/**
 * Bounded session-level LRU image cache keyed by client + imageId so re-opening
 * the transcript never re-requests the same image. Entries retain only the
 * validated dataUrl and metadata (never raw base64 or secrets).
 */
let imageCaches = new WeakMap<CoreClient, WechatImageCacheState>();
let imageInflight = new WeakMap<CoreClient, Map<string, Promise<CachedWechatImage | null>>>();

export function clearWechatImageCache(): void {
  imageCaches = new WeakMap<CoreClient, WechatImageCacheState>();
  imageInflight = new WeakMap<CoreClient, Map<string, Promise<CachedWechatImage | null>>>();
}

export function getWechatImageCacheStats(client?: CoreClient): { entries: number; bytes: number; ids: string[] } {
  const activeClient = client ?? getActiveProvider().client;
  const state = imageCaches.get(activeClient);
  if (!state) return { entries: 0, bytes: 0, ids: [] };
  const ids = [...state.entries.keys()];
  return { entries: ids.length, bytes: state.bytes, ids };
}

function cacheStateFor(client: CoreClient): WechatImageCacheState {
  let state = imageCaches.get(client);
  if (!state) {
    state = { entries: new Map<string, CachedWechatImage>(), bytes: 0 };
    imageCaches.set(client, state);
  }
  return state;
}

function inflightMapFor(client: CoreClient): Map<string, Promise<CachedWechatImage | null>> {
  let map = imageInflight.get(client);
  if (!map) {
    map = new Map<string, Promise<CachedWechatImage | null>>();
    imageInflight.set(client, map);
  }
  return map;
}

/** Data URLs are ASCII (allowlisted MIME + base64), so string length equals bytes. */
function cachedImageBytes(entry: CachedWechatImage): number {
  return entry.dataUrl.length;
}

function toCachedImage(image: WechatImage): CachedWechatImage | null {
  if (!image.dataUrl) return null;
  return {
    ok: image.ok,
    id: image.id,
    format: image.format,
    mime: image.mime,
    size: image.size,
    encryption: image.encryption,
    dataUrl: image.dataUrl,
  };
}

function putCachedImage(state: WechatImageCacheState, imageId: string, entry: CachedWechatImage): void {
  const existing = state.entries.get(imageId);
  if (existing) {
    state.entries.delete(imageId);
    state.bytes -= cachedImageBytes(existing);
  }
  state.entries.set(imageId, entry);
  state.bytes += cachedImageBytes(entry);
  while (state.entries.size > WECHAT_IMAGE_CACHE_MAX_ENTRIES || state.bytes > WECHAT_IMAGE_CACHE_MAX_BYTES) {
    const oldest = state.entries.keys().next();
    if (oldest.done) break;
    const oldestEntry = state.entries.get(oldest.value);
    state.entries.delete(oldest.value);
    if (oldestEntry) state.bytes -= cachedImageBytes(oldestEntry);
  }
  if (state.bytes < 0) state.bytes = 0;
}

function peekCachedImage(client: CoreClient, imageId: string): CachedWechatImage | null {
  const state = cacheStateFor(client);
  const entry = state.entries.get(imageId);
  if (!entry) return null;
  // LRU hit: move the entry to the tail (most-recently-used).
  state.entries.delete(imageId);
  state.entries.set(imageId, entry);
  return entry;
}

export function loadWechatImage(
  client: CoreClient,
  imageId: string,
  params: { talker?: string; ts?: number },
): Promise<CachedWechatImage | null> {
  const cached = peekCachedImage(client, imageId);
  if (cached) return Promise.resolve(cached);
  const inflight = inflightMapFor(client);
  const pending = inflight.get(imageId);
  if (pending) return pending;
  const promise = client
    .getWechatImage(imageId, params)
    .then((image) => {
      // Only successful, validated images are cached; the raw base64 is dropped here.
      const entry = toCachedImage(image);
      if (!entry) return null;
      putCachedImage(cacheStateFor(client), imageId, entry);
      return entry;
    })
    .finally(() => {
      inflight.delete(imageId);
    });
  inflight.set(imageId, promise);
  return promise;
}

/** "V2 解密" / "明文" badge label for the image metadata. */
export function imageEncryptionLabel(encryption: string): string {
  const normalized = encryption.trim().toLowerCase();
  if (!normalized || normalized === 'none' || normalized === 'plain' || normalized === 'plaintext' || normalized === 'clear') {
    return '明文';
  }
  if (normalized.includes('v2') || normalized.includes('aes') || normalized.includes('dat')) return 'V2 解密';
  return encryption.trim();
}

export function formatImageSize(size: number): string {
  if (!Number.isFinite(size) || size <= 0) return '0 KB';
  return `${(size / 1024).toFixed(1)} KB`;
}

/** Human-readable file size for file-attachment badges (e.g. "1.2 MB"). */
export function formatFileSize(size: number): string {
  if (!Number.isFinite(size) || size <= 0) return '0 B';
  if (size < 1024) return `${Math.round(size)} B`;
  const kb = size / 1024;
  if (kb < 1024) return `${kb.toFixed(1)} KB`;
  const mb = kb / 1024;
  if (mb < 1024) return `${mb.toFixed(1)} MB`;
  return `${(mb / 1024).toFixed(1)} GB`;
}

/**
 * Bracketed quote prefix: `回复 张三「引用：内容」：回复正文`.
 * Matches up to the paired closing 」 so colons inside the quoted text never
 * terminate the prefix early (supports both Chinese and ASCII colons).
 */
const QUOTE_PREFIX_RE = /^回复\s+[^「\n]+「[\s\S]*?」[：:]\s*/;
/** Legacy plain prefix without a bracketed quote block: `回复 张三：回复正文`. */
const QUOTE_PLAIN_PREFIX_RE = /^回复\s+([^：:\n]{1,40})[：:]\s*/;
const QUOTE_SENDER_RE = /^回复\s+([^「：:\n]+?)\s*[「：:]/;
const IMAGE_PLACEHOLDER_RE = /^\[(图片|image|动画表情|表情)\]$/i;
const IMAGE_XML_RE = /^\s*(?:<\?xml\b|<msg\b|<img\b)/i;
const STRUCTURED_PLACEHOLDER_RE = /^\[(文件|链接|小程序|合并转发|聊天记录|卡片|名片|app消息)\]$/i;
const SYSTEM_NOTICE_RAW_XML_RE =
  /<\s*\/?\s*(?:sysmsg|voipmsg)\b|<\?xml\b|^\s*<\s*msg\b|\b(?:aeskey|tpauthkey)\s*=/i;
const RAW_SYSMSG_CONTENT_RE = /<\s*\/?\s*sysmsg\b/i;
const SYSTEM_NOTICE_TAG_RE = /<\/?[A-Za-z_][^>]*>/g;
const SYSTEM_NOTICE_HEX_KEY_RE = /\b(?:0x)?[0-9a-f]{64,96}\b/gi;
const SYSTEM_NOTICE_API_KEY_RE = /\bsk-[A-Za-z0-9_-]{4,}\b/g;
const SYSTEM_NOTICE_BEARER_RE = /\b(Bearer)[ \t]+[A-Za-z0-9._~+/=-]{6,}/gi;

/**
 * Defensive display text for centered WeChat system notices (msgType 10000 /
 * 10002). Raw `<sysmsg>` XML or CDN key attributes never reach the DOM, and
 * legacy/mock payloads receive the same high-confidence secret scrubbing as
 * core `redact.Scrub`.
 */
export function formatSystemNoticeContent(content: string | null | undefined): string {
  const raw = (content ?? '').trim();
  if (!raw) return '[系统消息]';
  if (SYSTEM_NOTICE_RAW_XML_RE.test(raw)) return '[系统消息]';
  let text = raw
    .replace(SYSTEM_NOTICE_HEX_KEY_RE, '[REDACTED]')
    .replace(SYSTEM_NOTICE_API_KEY_RE, 'sk-[REDACTED]')
    .replace(SYSTEM_NOTICE_BEARER_RE, '$1 [REDACTED]');
  if (text.includes('<')) {
    text = text.replace(SYSTEM_NOTICE_TAG_RE, '');
  }
  text = text.replace(/\s+/g, ' ').trim();
  if (!text) return '[系统消息]';
  if (SYSTEM_NOTICE_RAW_XML_RE.test(text)) return '[系统消息]';
  return text;
}

const CARD_KIND_LABELS: Record<ContextCardKind, string> = {
  link: '链接',
  miniprogram: '小程序',
  forward: '合并转发',
};

/**
 * Derive the clean reply body for a quote-reply message. When the wire text
 * repeats the `回复 <sender>「<quoted>」：` prefix (or re-embeds the quoted text
 * verbatim), strip it so the quote box above and the reply body never
 * duplicate content. Only applied when the message actually carries `quote`.
 */
export function quoteReplyBody(message: Pick<TaskContextMessage, 'content' | 'quote'>): string {
  const content = message.content.trim();
  if (!message.quote) return content;
  if (!content) return '';
  const referContent = message.quote.referContent.trim();
  const match = QUOTE_PREFIX_RE.exec(content) ?? QUOTE_PLAIN_PREFIX_RE.exec(content);
  if (!match) {
    if (referContent && content === referContent) return '';
    return content;
  }
  let body = content.slice(match[0].length).trim();
  if (referContent && body.startsWith(referContent)) {
    body = body.slice(referContent.length).trim();
  }
  return body;
}

export function quoteReferSender(message: Pick<TaskContextMessage, 'content' | 'quote'>): string {
  const explicit = message.quote?.referSender.trim() ?? '';
  if (explicit) return explicit;
  const match = QUOTE_SENDER_RE.exec(message.content.trim());
  return match?.[1]?.trim() || '未知成员';
}

function attachmentExtension(attachment: ContextAttachment): string {
  const explicit = (attachment.fileExt ?? '').replace(/^\.+/, '').trim();
  if (explicit) return explicit.toUpperCase();
  const match = /\.([A-Za-z0-9]{1,10})$/.exec(attachment.fileName.trim());
  return match ? match[1]!.toUpperCase() : '';
}

function showStructuredContent(message: TaskContextMessage): boolean {
  const content = message.content.trim();
  if (!content) return false;
  if (STRUCTURED_PLACEHOLDER_RE.test(content)) return false;
  if (message.attachment) {
    const fileName = message.attachment.fileName.trim();
    if (fileName && (content === fileName || content === `[文件] ${fileName}` || content === `[文件]${fileName}`)) {
      return false;
    }
    if (/^\[文件\]/.test(content)) return false;
  }
  if (message.card) {
    const title = message.card.title.trim();
    const description = message.card.description?.trim() ?? '';
    if ((title && content === title) || (description && content === description)) return false;
    if (/^\[(链接|小程序|合并转发)\]/.test(content)) return false;
  }
  return true;
}

function ContextQuoteBlock({ quote, sender }: { quote: ContextQuote; sender: string }) {
  const referContent = quote.referContent.trim();
  return (
    <div className="qq-chat-quote" title={referContent || undefined}>
      <div className="qq-chat-quote__head">回复 {sender}：</div>
      {referContent ? (
        <div className="qq-chat-quote__text" title={referContent}>
          {referContent}
        </div>
      ) : null}
    </div>
  );
}

function ContextFileBlock({ attachment }: { attachment: ContextAttachment }) {
  const fileName = attachment.fileName.trim() || '未命名文件';
  const metaParts: string[] = [];
  const ext = attachmentExtension(attachment);
  if (ext) metaParts.push(ext);
  if (typeof attachment.fileSize === 'number' && Number.isFinite(attachment.fileSize) && attachment.fileSize >= 0) {
    metaParts.push(formatFileSize(attachment.fileSize));
  }
  const meta = metaParts.join(' · ');
  return (
    <div className="qq-chat-file" role="group" aria-label={`文件附件：${fileName}`}>
      <span className="qq-chat-file__icon" aria-hidden="true">
        <Glyph name="file" size={18} />
      </span>
      <span className="qq-chat-file__body">
        <span className="qq-chat-file__name" title={fileName}>
          {fileName}
        </span>
        {meta ? <span className="qq-chat-file__meta">{meta}</span> : null}
      </span>
    </div>
  );
}

function ContextCardBlock({ card }: { card: ContextCard }) {
  const kind: ContextCardKind =
    card.kind === 'miniprogram' || card.kind === 'forward' ? card.kind : 'link';
  const kindLabel = CARD_KIND_LABELS[kind];
  const title = card.title.trim() || '（无标题卡片）';
  const description = card.description?.trim() ?? '';
  const appName = card.appName?.trim() ?? '';
  return (
    <div
      className={`qq-chat-card qq-chat-card--${kind}`}
      data-card-kind={kind}
      role="group"
      aria-label={`${kindLabel}卡片：${title}`}
    >
      <div className="qq-chat-card__head">
        <span className="qq-chat-card__tag">{kindLabel}</span>
        {appName ? <span className="qq-chat-card__app">{appName}</span> : null}
      </div>
      <div className="qq-chat-card__title" title={title}>
        {title}
      </div>
      {description ? (
        <div className="qq-chat-card__desc" title={description}>
          {description}
        </div>
      ) : null}
    </div>
  );
}

function ContextImageAttachment({
  message,
  talker,
  onOpen,
}: {
  message: TaskContextMessage;
  talker: string;
  onOpen: (image: CachedWechatImage, dataUrl: string) => void;
}) {
  const imageId = message.imageId ?? '';
  const ts = message.time ?? undefined;
  const [load, setLoad] = useState<ImageLoadState>(() => {
    const cached = peekCachedImage(getActiveProvider().client, imageId);
    if (cached) return { status: 'ready', image: cached, dataUrl: cached.dataUrl };
    return { status: 'loading' };
  });
  const [attempt, setAttempt] = useState(0);
  const thumbRef = useRef<HTMLImageElement | null>(null);
  const [thumbLoaded, setThumbLoaded] = useState(false);
  const readyDataUrl = load.status === 'ready' ? load.dataUrl : '';

  useEffect(() => {
    setThumbLoaded(false);
  }, [readyDataUrl]);

  useEffect(() => {
    if (load.status !== 'ready') return;
    const image = thumbRef.current;
    if (image && image.complete && image.naturalWidth > 0) setThumbLoaded(true);
  }, [load.status, readyDataUrl]);

  useEffect(() => {
    if (!imageId) return;
    let cancelled = false;
    const client = getActiveProvider().client;
    const cached = peekCachedImage(client, imageId);
    if (cached) {
      setLoad({ status: 'ready', image: cached, dataUrl: cached.dataUrl });
      return;
    }
    setLoad({ status: 'loading' });
    loadWechatImage(client, imageId, { talker: talker || undefined, ts })
      .then((image) => {
        if (cancelled) return;
        if (!image) {
          setLoad({ status: 'error', message: '图片数据校验失败' });
          return;
        }
        setLoad({ status: 'ready', image, dataUrl: image.dataUrl });
      })
      .catch((error: unknown) => {
        if (cancelled) return;
        const parsed = parseCoreError(error);
        let message: string;
        if (parsed.status === 415 || /wxgf|unsupported image format/i.test(parsed.message)) {
          message = '该图片为微信专有 wxgf 格式且本机无 JPEG 缩略图，暂不支持预览';
        } else if (parsed.status === 404) {
          message = '本机未找到该图片缓存文件（可能尚未在微信中查看加载）';
        } else if (parsed.status === 413) {
          message = '图片体积超过本地预览上限';
        } else if (parsed.status === 422 || /image[_ -]?key|图片密钥|v2\s*图片/i.test(parsed.message)) {
          message = '需要配置微信 V2 图片密钥（前往「微信数据」点击「自动识别」）';
        } else {
          message = parsed.message || '图片读取失败';
        }
        setLoad({ status: 'error', message });
      });
    return () => {
      cancelled = true;
    };
  }, [imageId, talker, ts, attempt]);

  return (
    <div className="qq-chat-image-card">
      {load.status === 'loading' ? (
        <div className="qq-chat-image-state" role="status" aria-live="polite">
          <Glyph name="sync" size={15} className="qq-spin" />
          <span>正在解密图片…</span>
        </div>
      ) : null}

      {load.status === 'error' ? (
        <div className="qq-chat-image-state qq-chat-image-state--error" role="alert">
          <span className="qq-chat-image-error-text">{load.message}</span>
          <button type="button" className="qq-btn qq-btn--sm" onClick={() => setAttempt((value) => value + 1)}>
            重试
          </button>
        </div>
      ) : null}

      {load.status === 'ready' ? (
        <button
          type="button"
          className="qq-chat-image-thumb-btn"
          aria-label="查看原图"
          title="点击查看原图"
          onClick={() => onOpen(load.image, load.dataUrl)}
        >
          <img
            ref={thumbRef}
            className={`qq-chat-image-thumb${thumbLoaded ? ' is-loaded' : ''}`}
            style={thumbLoaded ? undefined : { opacity: 0, animation: 'none' }}
            src={load.dataUrl}
            alt="微信聊天原图"
            data-loaded={thumbLoaded ? 'true' : 'false'}
            onLoad={() => setThumbLoaded(true)}
          />
          <span className="qq-chat-image-thumb-meta">
            <span>
              {imageEncryptionLabel(load.image.encryption)} · {formatImageSize(load.image.size)}
            </span>
            <span className="qq-chat-image-thumb-link">查看原图</span>
          </span>
        </button>
      ) : null}
    </div>
  );
}

interface TranscriptSource {
  task: Task | null;
  historyTarget: ChatHistoryTarget | null;
}

/**
 * Read-only Retro QQ 2007 chat transcript modal for a task's original WeChat
 * messages. Strictly read-only: no reply box, no send button, no forwarding.
 */
export function TaskContextModal() {
  const storeTask = useAppStore((state) => state.contextTask);
  const storeHistoryTarget = useAppStore((state) => state.contextHistoryTarget);
  const closeTaskContext = useAppStore((state) => state.closeTaskContext);

  const isOpen = Boolean(storeTask || storeHistoryTarget);
  const transcriptPresence = usePresence<TranscriptSource>(isOpen, {
    exitMs: 180,
    value: { task: storeTask, historyTarget: storeHistoryTarget },
  });
  const transcriptSource = transcriptPresence.presentValue;
  const task = transcriptSource?.task ?? null;
  const historyTarget = transcriptSource?.historyTarget ?? null;
  const hasTarget = Boolean(task || historyTarget);
  const transcriptExiting = transcriptPresence.phase === 'exiting';

  const [state, setState] = useState<LoadState>({ status: 'loading', context: null, error: null });
  const [stateKey, setStateKey] = useState('');
  const [reloadTick, setReloadTick] = useState(0);
  const [lightbox, setLightbox] = useState<LightboxState | null>(null);
  const bodyRef = useRef<HTMLDivElement | null>(null);

  const lightboxOpen = Boolean(lightbox);
  const lightboxPresence = usePresence<LightboxState>(lightboxOpen, {
    exitMs: 180,
    value: lightbox ?? undefined,
  });
  const lightboxView = lightboxPresence.presentValue ?? null;
  const lightboxExiting = lightboxPresence.phase === 'exiting';

  const historyMode = task === null && historyTarget !== null;
  const modeKey = task
    ? `task:${task.id}`
    : historyTarget
      ? `history:${historyTarget.talker}:${historyTarget.anchorSeq ?? ''}:${historyTarget.title ?? ''}`
      : '';

  const retry = useCallback(() => {
    setReloadTick((tick) => tick + 1);
  }, []);

  useEffect(() => {
    setLightbox(null);
  }, [modeKey]);

  useEffect(() => {
    if (!isOpen) setLightbox(null);
  }, [isOpen]);

  // Top-layer Escape order: Lightbox registers after the transcript modal so it
  // always pops first; both layers disable themselves while exiting.
  useTopLayerEscape(isOpen && !transcriptExiting, closeTaskContext);
  useTopLayerEscape(lightboxOpen && !lightboxExiting, () => setLightbox(null));

  useEffect(() => {
    if (!isOpen || (!task && !historyTarget)) return;
    let cancelled = false;
    setStateKey(modeKey);
    setState({ status: 'loading', context: null, error: null });
    const client = getActiveProvider().client;
    const request: Promise<ContextData> = task
      ? client.getTaskContext(task.id, { before: 5, after: 3 })
      : client.getChatHistory({
          talker: historyTarget!.talker,
          anchorSeq: historyTarget!.anchorSeq,
          before: 8,
          after: 8,
        });
    request
      .then((context) => {
        if (!cancelled) setState({ status: 'ready', context, error: null });
      })
      .catch((error: unknown) => {
        if (!cancelled) {
          setState({ status: 'error', context: null, error: parseCoreError(error).message });
        }
      });
    return () => {
      cancelled = true;
    };
  }, [isOpen, task, historyTarget, reloadTick, modeKey]);

  // Bring the anchored message into view once a history/task transcript loads.
  useEffect(() => {
    if (stateKey !== modeKey || state.status !== 'ready') return;
    const container = bodyRef.current;
    if (!container) return;
    const anchor = container.querySelector<HTMLElement>('.qq-chat-msg.is-anchor');
    if (anchor && typeof anchor.scrollIntoView === 'function') {
      try {
        anchor.scrollIntoView({ block: 'center' });
      } catch {
        // non-layout test environments may not implement scrollIntoView options
      }
    }
  }, [state, stateKey, modeKey]);

  if (!transcriptPresence.mounted || !hasTarget) return null;

  // Never flash the previous target's transcript while a new target loads.
  const visibleState: LoadState =
    stateKey === modeKey ? state : { status: 'loading', context: null, error: null };

  const closeOnBackdrop = (event: MouseEvent<HTMLDivElement>): void => {
    if (transcriptExiting) return;
    if (event.target === event.currentTarget) closeTaskContext();
  };

  const closeOnLightboxBackdrop = (event: MouseEvent<HTMLDivElement>): void => {
    if (lightboxExiting) return;
    if (event.target === event.currentTarget) setLightbox(null);
  };

  const context = visibleState.status === 'ready' ? visibleState.context : null;
  const messages = context?.messages ?? [];
  const talkerName = context?.talkerName || historyTarget?.talkerName || task?.chatName || '微信会话';
  const talker = context?.talker ?? historyTarget?.talker ?? '';
  const historyTitle = historyTarget?.title?.trim() || '聊天记录上下文';
  const infoTitle = task ? task.title : historyTitle;
  const headerTitle = task ? `查看原话 · ${talkerName}` : `${historyTitle} · ${talkerName}`;
  const anchorFallbackSeq =
    historyMode && historyTarget?.anchorSeq !== undefined ? historyTarget.anchorSeq : null;

  return (
    <>
      <div
        className="qq-context-backdrop"
        data-phase={transcriptPresence.phase}
        inert={transcriptExiting || undefined}
        aria-hidden={transcriptExiting || undefined}
        onTransitionEnd={transcriptPresence.onTransitionEnd}
        onMouseDown={closeOnBackdrop}
      >
        <div
          className="qq-context-modal"
          data-phase={transcriptPresence.phase}
          role="dialog"
          aria-modal="true"
          aria-label="查看微信原话"
          inert={transcriptExiting || undefined}
          aria-hidden={transcriptExiting || undefined}
          onTransitionEnd={transcriptPresence.onTransitionEnd}
          onMouseDown={(event) => event.stopPropagation()}
        >
          <header className="qq-context-modal__titlebar">
            <span className="qq-context-modal__title-icon" aria-hidden="true">
              <Glyph name="chat" size={15} />
            </span>
            <span className="qq-context-modal__title">{headerTitle}</span>
            <button
              type="button"
              className="qq-context-modal__close"
              aria-label="关闭原话窗口"
              title="关闭 (Esc)"
              disabled={transcriptExiting}
              onClick={closeTaskContext}
            >
              <Glyph name="close" size={11} />
            </button>
          </header>

          <div className="qq-context-modal__info">
            <div className="qq-context-modal__task-title" title={infoTitle}>
              {infoTitle}
            </div>
            <div className="qq-context-modal__meta">
              {task ? (
                <>
                  {task.platform !== 'wechat' ? <span className="qq-context-modal__source">手动创建待办</span> : null}
                  {task.senderName ? <span className="qq-context-modal__sender">发送者：{task.senderName}</span> : null}
                </>
              ) : (
                <>
                  <span className="qq-context-modal__source">{historyTarget?.talkerName || talkerName}</span>
                  {historyTarget?.anchorSeq !== undefined ? (
                    <span className="qq-context-modal__sender">定位消息 #{historyTarget.anchorSeq}</span>
                  ) : null}
                </>
              )}
            </div>
          </div>

          <div className="qq-context-modal__body" ref={bodyRef}>
            {visibleState.status === 'loading' ? (
              <div className="qq-context-state qq-context-state--loading" role="status" aria-live="polite">
                <Glyph name="sync" size={22} className="qq-spin" />
                <p className="qq-context-state__title">正在读取微信原话…</p>
                <div className="qq-context-skeleton" aria-hidden="true">
                  <div className="qq-skeleton" style={{ height: 14, width: '78%' }} />
                  <div className="qq-skeleton" style={{ height: 14, width: '58%' }} />
                  <div className="qq-skeleton" style={{ height: 14, width: '68%' }} />
                </div>
              </div>
            ) : null}

            {visibleState.status === 'error' ? (
              <div className="qq-context-state qq-context-state--error" role="alert">
                <Glyph name="expired" size={24} />
                <p className="qq-context-state__title">读取原话失败</p>
                <p className="qq-context-state__hint">{visibleState.error}</p>
                <button type="button" className="qq-btn qq-btn--sm" disabled={transcriptExiting} onClick={retry}>
                  <Glyph name="refresh" size={12} />
                  <span>重试</span>
                </button>
              </div>
            ) : null}

            {visibleState.status === 'ready' && context && !context.available ? (
              <div className="qq-context-state" role="status">
                <Glyph name="lock" size={24} />
                <p className="qq-context-state__title">暂不可查看原话</p>
                <p className="qq-context-state__hint">{context.reason || '暂无原话上下文'}</p>
              </div>
            ) : null}

            {visibleState.status === 'ready' && context && context.available && messages.length === 0 ? (
              <div className="qq-context-state" role="status">
                <Glyph name="chat" size={24} />
                <p className="qq-context-state__title">没有找到原话上下文</p>
              </div>
            ) : null}

            {visibleState.status === 'ready' && context && context.available && messages.length > 0 ? (
              <ol className="qq-chat-log" aria-label="微信聊天记录">
                {messages.map((message, index) => {
                  const self = message.isSelf;
                  const isAnchor =
                    message.isAnchor || (anchorFallbackSeq !== null && message.seq === anchorFallbackSeq);
                  const isSystemNotice =
                    message.msgType === 10000 ||
                    message.msgType === 10002 ||
                    RAW_SYSMSG_CONTENT_RE.test(message.content ?? '');
                  if (isSystemNotice) {
                    const systemText = formatSystemNoticeContent(message.content);
                    const systemClass = ['qq-chat-msg', 'is-system', isAnchor ? 'is-anchor' : '']
                      .filter(Boolean)
                      .join(' ');
                    return (
                      <li
                        key={`${message.seq}-${index}`}
                        className={systemClass}
                        data-anchor={isAnchor ? 'true' : 'false'}
                        data-self="false"
                        data-system="true"
                        data-seq={message.seq}
                        data-msg-type={message.msgType ?? ''}
                        data-app-msg-type={message.appMsgType ?? ''}
                      >
                        <div className="qq-chat-msg__system-pill">
                          <span className="qq-chat-msg__time">{formatContextTime(message)}</span>
                          <span className="qq-chat-msg__system-text">{systemText}</span>
                          {isAnchor ? <span className="qq-chat-msg__badge">命中原话</span> : null}
                        </div>
                      </li>
                    );
                  }
                  const displayName = self ? '我' : message.senderName || message.sender || '未知成员';
                  const isImage = message.msgType === 3;
                  const quote =
                    message.quote && (message.quote.referSender.trim() || message.quote.referContent.trim())
                      ? message.quote
                      : null;
                  const attachment = message.attachment ?? null;
                  const card = message.card ?? null;
                  const structured = attachment !== null || card !== null;
                  let bodyText = '';
                  if (quote) {
                    bodyText = quoteReplyBody(message);
                  } else {
                    const trimmedContent = message.content.trim();
                    const showRawText =
                      !isImage ||
                      (trimmedContent !== '' &&
                        !IMAGE_PLACEHOLDER_RE.test(trimmedContent) &&
                        !IMAGE_XML_RE.test(trimmedContent));
                    if (showRawText && (!structured || showStructuredContent(message))) {
                      bodyText = message.content;
                    }
                  }
                  const showBody = bodyText.trim() !== '';
                  const msgClass = [
                    'qq-chat-msg',
                    isAnchor ? 'is-anchor' : '',
                    self ? 'is-self' : '',
                    isImage ? 'is-image' : '',
                    quote ? 'is-quote' : '',
                    attachment ? 'is-attachment' : '',
                    card ? 'is-card' : '',
                  ]
                    .filter(Boolean)
                    .join(' ');
                  return (
                    <li
                      key={`${message.seq}-${index}`}
                      className={msgClass}
                      data-anchor={isAnchor ? 'true' : 'false'}
                      data-self={self ? 'true' : 'false'}
                      data-seq={message.seq}
                      data-msg-type={message.msgType ?? ''}
                      data-app-msg-type={message.appMsgType ?? ''}
                    >
                      <div className="qq-chat-msg__head">
                        <span className="qq-chat-msg__sender">{displayName}</span> <span className="qq-chat-msg__time">{formatContextTime(message)}</span>
                        {isAnchor ? (
                          <>
                            {' '}
                            <span className="qq-chat-msg__badge">命中原话</span>
                          </>
                        ) : null}
                      </div>
                      {quote ? <ContextQuoteBlock quote={quote} sender={quoteReferSender(message)} /> : null}
                      {showBody ? <p className="qq-chat-msg__content">{bodyText}</p> : null}
                      {attachment ? <ContextFileBlock attachment={attachment} /> : null}
                      {card ? <ContextCardBlock card={card} /> : null}
                      {isImage ? (
                        message.imageId && message.imageAvailable === true ? (
                          <ContextImageAttachment
                            message={message}
                            talker={talker}
                            onOpen={(image, dataUrl) => setLightbox({ image, dataUrl, senderName: displayName })}
                          />
                        ) : (
                          <p className="qq-chat-image-pill">[图片 · 本机未缓存或需配置 V2 图片密钥]</p>
                        )
                      ) : null}
                    </li>
                  );
                })}
              </ol>
            ) : null}
          </div>

          <footer className="qq-context-modal__foot">
            <button type="button" className="qq-btn qq-btn--sm" disabled={transcriptExiting} onClick={closeTaskContext}>
              关闭
            </button>
          </footer>
        </div>
      </div>

      {lightboxPresence.mounted && lightboxView ? (
        <div
          className="qq-image-lightbox"
          data-phase={lightboxPresence.phase}
          inert={lightboxExiting || undefined}
          aria-hidden={lightboxExiting || undefined}
          role="dialog"
          aria-modal="true"
          aria-label="原图预览"
          onTransitionEnd={lightboxPresence.onTransitionEnd}
          onMouseDown={closeOnLightboxBackdrop}
          onClick={closeOnLightboxBackdrop}
        >
          <div
            className="qq-image-lightbox__panel"
            data-phase={lightboxPresence.phase}
            inert={lightboxExiting || undefined}
            aria-hidden={lightboxExiting || undefined}
            onTransitionEnd={lightboxPresence.onTransitionEnd}
            onMouseDown={(event) => event.stopPropagation()}
          >
            <header className="qq-image-lightbox__titlebar">
              <span className="qq-image-lightbox__title">原图预览 · {lightboxView.senderName}</span>
              <span className="qq-image-lightbox__badge">{imageEncryptionLabel(lightboxView.image.encryption)}</span>
              <span className="qq-image-lightbox__size">{formatImageSize(lightboxView.image.size)}</span>
              <button
                type="button"
                className="qq-context-modal__close"
                aria-label="关闭原图预览"
                title="关闭预览 (Esc)"
                disabled={lightboxExiting}
                onClick={() => setLightbox(null)}
              >
                <Glyph name="close" size={11} />
              </button>
            </header>
            <div className="qq-image-lightbox__stage">
              <img className="qq-image-lightbox__img" src={lightboxView.dataUrl} alt="微信聊天原图预览" />
            </div>
            <footer className="qq-image-lightbox__foot">
              <button
                type="button"
                className="qq-btn qq-btn--sm"
                disabled={lightboxExiting}
                onClick={() => setLightbox(null)}
              >
                关闭预览
              </button>
            </footer>
          </div>
        </div>
      ) : null}
    </>
  );
}

export default TaskContextModal;
