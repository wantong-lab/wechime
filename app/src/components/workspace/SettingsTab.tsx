import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react';
import { normalizeMentionOnlySessions, normalizeSelfAliases } from '../../api/normalize';
import type { ConfigUpdate, ExtractStrictness, SyncRun } from '../../api/types';
import { useAppStore, type SettingsSection } from '../../stores/appStore';
import { Glyph, type GlyphName } from '../../themes/qq-2007/icons';

const SETTINGS_SECTIONS: Array<{ id: SettingsSection; label: string; icon: GlyphName; subtitle: string }> = [
  { id: 'wechat', label: '微信数据', icon: 'database', subtitle: '本地只读快照解密 · 数据库与 V2 图片密钥' },
  { id: 'ai', label: 'AI 引擎', icon: 'bot', subtitle: '模型后端 · 提取严格度与降噪 · 多模态识图' },
  { id: 'sync', label: '同步与提醒', icon: 'sync', subtitle: '自动同步策略 · 会话过滤 · 通知与 Apple 提醒事项' },
  { id: 'system', label: '系统与环境', icon: 'shield', subtitle: '0600 UDS 本地核心 · 运行状态与预览模式' },
];
import { formatDateTime, formatLatency, formatRelativeTime, maskWxid } from '../../utils/format';
import {
  filterWechatSessions,
  parseSessionList,
  toggleIgnoreSession,
  toggleWatchSession,
} from '../../utils/sessions';
import { useClock } from '../common/useClock';

const BACKENDS: Array<{ id: string; name: string; desc: string; defaultModel: string; defaultBaseUrl: string }> = [
  { id: 'ollama', name: 'Ollama', desc: '本地优先 · 无需 API Key', defaultModel: 'qwen2.5:14b', defaultBaseUrl: 'http://127.0.0.1:11434' },
  { id: 'deepseek', name: 'DeepSeek', desc: '云端高性价比 · 需 API Key', defaultModel: 'deepseek-chat', defaultBaseUrl: 'https://api.deepseek.com' },
  { id: 'openai_compatible', name: 'OpenAI 兼容', desc: '自定义 /v1/chat/completions 服务', defaultModel: '', defaultBaseUrl: '' },
];

const DEFAULT_BASE_URLS = new Set(BACKENDS.map((item) => item.defaultBaseUrl).filter(Boolean));
const DEFAULT_MODELS = new Set(BACKENDS.map((item) => item.defaultModel).filter(Boolean));
const STRICTNESS_OPTIONS: Array<{ id: ExtractStrictness; label: string; hint: string }> = [
  { id: 'strict', label: '严格（少误报）', hint: '只提取明确可执行的待办，适合高频群聊' },
  { id: 'balanced', label: '标准（推荐）', hint: '在误报与遗漏之间保持平衡' },
  { id: 'relaxed', label: '宽松（少遗漏）', hint: '尽量保留可能的待办，适合低噪通知群' },
];
const TIME_RE = /^([01]?\d|2[0-3]):[0-5]\d$/;
const HEX_KEY_RE = /^[0-9a-fA-F]{64}$/;
const DEFAULT_REMINDERS_LIST_NAME = '微信待办';

function sanitizeNumber(value: number, fallback: number, min: number, max: number): number {
  if (!Number.isFinite(value)) return fallback;
  return Math.min(max, Math.max(min, Math.round(value)));
}

function runStatusInfo(status: string): { label: string; tone: 'ok' | 'fail' | 'run' | 'idle' } {
  const normalized = status.toLowerCase();
  if (['completed', 'success', 'succeeded', 'done'].includes(normalized)) return { label: '完成', tone: 'ok' };
  if (['failed', 'error'].includes(normalized)) return { label: '失败', tone: 'fail' };
  if (['running', 'in_progress', 'queued', 'pending'].includes(normalized)) return { label: '进行中', tone: 'run' };
  return { label: status || '未知', tone: 'idle' };
}

function runModeLabel(run: SyncRun): string {
  return run.mode === 'rescan' ? `补扫 ${run.lookbackHours ?? 3}h` : '增量同步';
}

function Switch({
  checked,
  onChange,
  label,
  disabled,
}: {
  checked: boolean;
  onChange: (next: boolean) => void;
  label: string;
  disabled?: boolean;
}) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      disabled={disabled}
      className={`qq-switch${checked ? ' is-on' : ''}`}
      onClick={() => onChange(!checked)}
    >
      <span className="qq-switch__thumb" />
    </button>
  );
}

function sameList(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((value, index) => value === b[index]);
}

/** Settings & Sync tab: macOS read-only DB panel, AI backend, sync policy, runs log. */
export function SettingsTab() {
  const now = useClock(30_000);
  const settingsSection = useAppStore((state) => state.settingsSection);
  const setSettingsSection = useAppStore((state) => state.setSettingsSection);
  const config = useAppStore((state) => state.config);
  const health = useAppStore((state) => state.health);
  const wechat = useAppStore((state) => state.wechat);
  const wechatBusy = useAppStore((state) => state.wechatBusy);
  const syncing = useAppStore((state) => state.syncing);
  const syncProgress = useAppStore((state) => state.syncProgress);
  const syncRuns = useAppStore((state) => state.syncRuns);
  const savingConfig = useAppStore((state) => state.savingConfig);
  const syncingReminders = useAppStore((state) => state.syncingReminders);
  const testingLlm = useAppStore((state) => state.testingLlm);
  const llmTest = useAppStore((state) => state.llmTest);
  const providerMode = useAppStore((state) => state.providerMode);
  const previewToggleAllowed = useAppStore((state) => state.previewToggleAllowed);
  const hostStatus = useAppStore((state) => state.hostStatus);
  const connected = useAppStore((state) => state.connected);
  const connectionError = useAppStore((state) => state.connectionError);
  const wechatSessions = useAppStore((state) => state.wechatSessions);
  const sessionsAvailable = useAppStore((state) => state.sessionsAvailable);
  const sessionsLoading = useAppStore((state) => state.sessionsLoading);
  const sessionsError = useAppStore((state) => state.sessionsError);
  const sendingTestNotification = useAppStore((state) => state.sendingTestNotification);

  const refreshAll = useAppStore((state) => state.refreshAll);
  const refreshSyncRuns = useAppStore((state) => state.refreshSyncRuns);
  const decryptWechat = useAppStore((state) => state.decryptWechat);
  const importLegacyKeys = useAppStore((state) => state.importLegacyKeys);
  const addWechatKey = useAppStore((state) => state.addWechatKey);
  const setWechatImageKey = useAppStore((state) => state.setWechatImageKey);
  const autoDeriveWechatImageKey = useAppStore((state) => state.autoDeriveWechatImageKey);
  const saveConfig = useAppStore((state) => state.saveConfig);
  const syncReminders = useAppStore((state) => state.syncReminders);
  const testLlm = useAppStore((state) => state.testLlm);
  const runSync = useAppStore((state) => state.runSync);
  const setPreviewMode = useAppStore((state) => state.setPreviewMode);
  const pushToast = useAppStore((state) => state.pushToast);
  const refreshWechatSessions = useAppStore((state) => state.refreshWechatSessions);
  const sendTestNotification = useAppStore((state) => state.sendTestNotification);

  // Form state mirrors the saved config; API key input stays local-only and is cleared after save.
  const [enabled, setEnabled] = useState(true);
  const [backend, setBackend] = useState<string>('ollama');
  const [model, setModel] = useState('');
  const [baseUrl, setBaseUrl] = useState('');
  const [intervalMinutes, setIntervalMinutes] = useState(15);
  const [quietStart, setQuietStart] = useState('23:00');
  const [quietEnd, setQuietEnd] = useState('08:00');
  const [maxSessions, setMaxSessions] = useState(30);
  const [watchText, setWatchText] = useState('');
  const [ignoreText, setIgnoreText] = useState('');
  const [notificationsEnabled, setNotificationsEnabled] = useState(true);
  const [extractStrictness, setExtractStrictness] = useState<ExtractStrictness>('balanced');
  const [noiseKeywords, setNoiseKeywords] = useState<string[]>([]);
  const [noiseInput, setNoiseInput] = useState('');
  const noiseComposingRef = useRef(false);
  const [selfAliasesText, setSelfAliasesText] = useState('');
  const [mentionOnlySessions, setMentionOnlySessions] = useState<string[]>([]);
  const [apiKeyInput, setApiKeyInput] = useState('');
  const [visionEnabled, setVisionEnabled] = useState(false);
  const [visionModel, setVisionModel] = useState('');
  const [visionMaxImagesPerSync, setVisionMaxImagesPerSync] = useState(6);
  const [attachmentExtractEnabled, setAttachmentExtractEnabled] = useState(true);
  const [remindersEnabled, setRemindersEnabled] = useState(false);
  const [remindersListName, setRemindersListName] = useState(DEFAULT_REMINDERS_LIST_NAME);
  const [formError, setFormError] = useState<string | null>(null);
  const [sessionQuery, setSessionQuery] = useState('');
  const [groupsOnly, setGroupsOnly] = useState(false);

  const [keyFormOpen, setKeyFormOpen] = useState(false);
  const [keyHex, setKeyHex] = useState('');
  const [wxid, setWxid] = useState('');
  const [keyError, setKeyError] = useState<string | null>(null);
  const [keySaving, setKeySaving] = useState(false);
  const [imageKeyInput, setImageKeyInput] = useState('');
  const [imageKeyError, setImageKeyError] = useState<string | null>(null);
  const [imageKeyMessage, setImageKeyMessage] = useState<string | null>(null);
  const [imageKeySaving, setImageKeySaving] = useState(false);

  useEffect(() => {
    if (!config) return;
    setEnabled(config.enabled);
    setBackend(config.backend);
    setModel(config.model);
    setBaseUrl(config.baseUrl);
    setIntervalMinutes(config.intervalMinutes);
    setQuietStart(config.quietHoursStart);
    setQuietEnd(config.quietHoursEnd);
    setMaxSessions(config.maxSessions);
    setWatchText(config.watchSessions.join('\n'));
    setIgnoreText(config.ignoreSessions.join('\n'));
    setNotificationsEnabled(config.notificationsEnabled);
    setExtractStrictness(config.extractStrictness ?? 'balanced');
    setNoiseKeywords([...(config.noiseKeywords ?? [])]);
    setNoiseInput('');
    setSelfAliasesText((config.selfAliases ?? []).join('\n'));
    setMentionOnlySessions([...(config.mentionOnlySessions ?? [])]);
    setApiKeyInput('');
    setVisionEnabled(config.visionEnabled ?? false);
    setVisionModel(config.visionModel ?? '');
    setVisionMaxImagesPerSync(config.visionMaxImagesPerSync ?? 6);
    setRemindersEnabled(config.remindersEnabled ?? false);
    setRemindersListName(config.remindersListName || DEFAULT_REMINDERS_LIST_NAME);
    setAttachmentExtractEnabled(config.attachmentExtractEnabled ?? true);
  }, [config]);

  useEffect(() => {
    void refreshWechatSessions({ limit: 80 });
  }, [refreshWechatSessions]);

  const watchList = useMemo(() => parseSessionList(watchText), [watchText]);
  const ignoreList = useMemo(() => parseSessionList(ignoreText), [ignoreText]);
  const selfAliasList = useMemo(() => normalizeSelfAliases(selfAliasesText), [selfAliasesText]);
  const mentionOnlyList = useMemo(() => normalizeMentionOnlySessions(mentionOnlySessions), [mentionOnlySessions]);
  const wechatSessionNames = useMemo(() => {
    const names = new Map<string, string>();
    for (const session of wechatSessions) {
      const name = session.name.trim();
      if (session.talker && name) names.set(session.talker, name);
    }
    return names;
  }, [wechatSessions]);
  const visibleSessions = useMemo(
    () => filterWechatSessions(wechatSessions, sessionQuery, groupsOnly),
    [wechatSessions, sessionQuery, groupsOnly],
  );

  const dirty = useMemo(() => {
    if (!config) return false;
    return (
      enabled !== config.enabled ||
      backend !== config.backend ||
      model.trim() !== config.model ||
      baseUrl.trim() !== config.baseUrl ||
      intervalMinutes !== config.intervalMinutes ||
      quietStart !== config.quietHoursStart ||
      quietEnd !== config.quietHoursEnd ||
      maxSessions !== config.maxSessions ||
      !sameList(watchList, config.watchSessions) ||
      !sameList(ignoreList, config.ignoreSessions) ||
      notificationsEnabled !== config.notificationsEnabled ||
      extractStrictness !== (config.extractStrictness ?? 'balanced') ||
      !sameList(noiseKeywords, config.noiseKeywords ?? []) ||
      !sameList(selfAliasList, config.selfAliases ?? []) ||
      !sameList(mentionOnlyList, config.mentionOnlySessions ?? []) ||
      visionEnabled !== (config.visionEnabled ?? false) ||
      visionModel.trim() !== (config.visionModel ?? '') ||
      visionMaxImagesPerSync !== (config.visionMaxImagesPerSync ?? 6) ||
      remindersEnabled !== (config.remindersEnabled ?? false) ||
      remindersListName.trim() !== (config.remindersListName || DEFAULT_REMINDERS_LIST_NAME) ||
      attachmentExtractEnabled !== (config.attachmentExtractEnabled ?? true) ||
      apiKeyInput.trim() !== ''
    );
  }, [
    config,
    enabled,
    backend,
    model,
    baseUrl,
    intervalMinutes,
    quietStart,
    quietEnd,
    maxSessions,
    watchList,
    ignoreList,
    notificationsEnabled,
    extractStrictness,
    noiseKeywords,
    selfAliasList,
    mentionOnlyList,
    visionEnabled,
    visionModel,
    visionMaxImagesPerSync,
    remindersEnabled,
    remindersListName,
    attachmentExtractEnabled,
    apiKeyInput,
  ]);

  const applySessionLists = (next: { watch: string[]; ignore: string[] }): void => {
    setWatchText(next.watch.join('\n'));
    setIgnoreText(next.ignore.join('\n'));
  };

  const handleToggleWatchSession = (name: string): void => {
    applySessionLists(toggleWatchSession(watchList, ignoreList, name));
  };

  const handleToggleIgnoreSession = (name: string, talker?: string): void => {
    applySessionLists(toggleIgnoreSession(watchList, ignoreList, name));
    if (talker) {
      setMentionOnlySessions((current) =>
        current.includes(talker) ? normalizeMentionOnlySessions(current.filter((item) => item !== talker)) : current,
      );
    }
  };

  const handleToggleMentionOnlySession = (talker: string, name: string): void => {
    const target = talker.trim();
    if (!target) return;
    if (mentionOnlyList.includes(target)) {
      setMentionOnlySessions(mentionOnlyList.filter((item) => item !== target));
      return;
    }
    setMentionOnlySessions(normalizeMentionOnlySessions([...mentionOnlyList, target]));
    // Mutual exclusion with ignoreSessions: enabling 仅 @我 clears the
    // session from the ignore list by both its exact talker and display name.
    const displayName = name.trim();
    const nextIgnore = ignoreList.filter((item) => item !== target && item !== displayName);
    if (nextIgnore.length !== ignoreList.length) {
      applySessionLists({ watch: watchList, ignore: nextIgnore });
    }
  };

  const handleRemoveMentionOnly = (talker: string): void => {
    setMentionOnlySessions((current) => normalizeMentionOnlySessions(current.filter((item) => item !== talker)));
  };

  const handleRemoveWatch = (name: string): void => {
    applySessionLists({ watch: watchList.filter((item) => item !== name), ignore: ignoreList });
  };

  const handleRemoveIgnore = (name: string): void => {
    applySessionLists({ watch: watchList, ignore: ignoreList.filter((item) => item !== name) });
  };

  const handleBackendChange = (next: string): void => {
    const previousBase = baseUrl.trim();
    const previousModel = model.trim();
    const nextPreset = BACKENDS.find((item) => item.id === next);
    setBackend(next);
    if (!previousBase || DEFAULT_BASE_URLS.has(previousBase)) setBaseUrl(nextPreset?.defaultBaseUrl ?? '');
    if (!previousModel || DEFAULT_MODELS.has(previousModel)) setModel(nextPreset?.defaultModel ?? '');
  };

  const handleAddNoiseKeyword = (): void => {
    const value = noiseInput.trim();
    if (!value) return;
    setNoiseKeywords((current) => (current.includes(value) ? current : [...current, value]));
    setNoiseInput('');
  };

  const handleRemoveNoiseKeyword = (keyword: string): void => {
    setNoiseKeywords((current) => current.filter((item) => item !== keyword));
  };

  const handleNoiseInputKeyDown = (event: KeyboardEvent<HTMLInputElement>): void => {
    if (noiseComposingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === 'Enter') {
      event.preventDefault();
      handleAddNoiseKeyword();
    }
  };

  const handleSaveConfig = async (): Promise<void> => {
    setFormError(null);
    if (!TIME_RE.test(quietStart.trim()) || !TIME_RE.test(quietEnd.trim())) {
      setFormError('免打扰时间格式应为 HH:MM，例如 23:00 与 08:00');
      return;
    }
    if (!Number.isFinite(intervalMinutes) || intervalMinutes < 1) {
      setFormError('同步间隔必须大于等于 1 分钟');
      return;
    }
    if (!Number.isFinite(maxSessions) || maxSessions < 1) {
      setFormError('单次最多扫描会话数必须大于等于 1');
      return;
    }
    const safeIgnore = ignoreList;
    const safeWatch = watchList.filter((name) => !safeIgnore.includes(name));
    const safeRemindersListName = remindersListName.trim().slice(0, 64) || DEFAULT_REMINDERS_LIST_NAME;
    const update: ConfigUpdate = {
      enabled,
      backend,
      model: model.trim(),
      base_url: baseUrl.trim(),
      interval_minutes: sanitizeNumber(intervalMinutes, 15, 1, 1440),
      quiet_hours_start: quietStart.trim(),
      quiet_hours_end: quietEnd.trim(),
      max_sessions: sanitizeNumber(maxSessions, 30, 1, 200),
      watch_sessions: safeWatch,
      ignore_sessions: safeIgnore,
      notifications_enabled: notificationsEnabled,
      extract_strictness: extractStrictness,
      noise_keywords: noiseKeywords,
      selfAliases: selfAliasList,
      mentionOnlySessions: mentionOnlyList,
      vision_enabled: visionEnabled,
      vision_model: visionModel.trim(),
      vision_max_images_per_sync: sanitizeNumber(visionMaxImagesPerSync, 6, 1, 20),
      reminders_enabled: remindersEnabled,
      reminders_list_name: safeRemindersListName,
      attachment_extract_enabled: attachmentExtractEnabled,
    };
    const key = apiKeyInput.trim();
    if (key) update.api_key = key;
    const saved = await saveConfig(update);
    if (saved) {
      setApiKeyInput('');
      setFormError(null);
    }
  };

  const handleAddKey = async (): Promise<void> => {
    setKeyError(null);
    const value = keyHex.trim();
    if (!HEX_KEY_RE.test(value)) {
      setKeyError('密钥必须为 64 位十六进制字符串（32 字节）');
      return;
    }
    setKeySaving(true);
    const result = await addWechatKey(value, wxid.trim() || undefined);
    setKeySaving(false);
    if (result.ok) {
      setKeyHex('');
      setWxid('');
      setKeyFormOpen(false);
    } else {
      setKeyError(result.message || '密钥校验失败');
    }
  };

  const handleSaveImageKey = async (): Promise<void> => {
    setImageKeyError(null);
    setImageKeyMessage(null);
    const value = imageKeyInput.trim();
    if (!value) {
      setImageKeyError('请先粘贴微信 V2 图片密钥');
      return;
    }
    setImageKeySaving(true);
    const result = await setWechatImageKey(value);
    setImageKeySaving(false);
    if (result.ok) {
      setImageKeyInput('');
      setImageKeyMessage(result.message);
    } else {
      setImageKeyError(result.message || '图片密钥校验失败');
    }
  };

  const handleAutoDeriveImageKey = async (): Promise<void> => {
    setImageKeyError(null);
    setImageKeyMessage(null);
    setImageKeySaving(true);
    const result = await autoDeriveWechatImageKey();
    setImageKeySaving(false);
    if (result.ok) {
      setImageKeyInput('');
      setImageKeyMessage(result.message);
    } else {
      setImageKeyError(result.message || '离线自动识别失败，请手动输入密钥');
    }
  };

  const handleTestLlm = async (): Promise<void> => {
    if (dirty) pushToast('info', '提示：测试使用已保存的配置，本次修改尚未保存');
    await testLlm();
  };

  const handleSyncReminders = async (): Promise<void> => {
    const listName = remindersListName.trim().slice(0, 64) || config?.remindersListName || DEFAULT_REMINDERS_LIST_NAME;
    await syncReminders({ force: true, listName });
  };

  const sortedRuns = useMemo(() => {
    return [...syncRuns].sort((a, b) => {
      const ta = a.startedAt ? new Date(a.startedAt).getTime() : 0;
      const tb = b.startedAt ? new Date(b.startedAt).getTime() : 0;
      return tb - ta;
    });
  }, [syncRuns]);

  const apiKeyPlaceholder = config?.apiKeySet
    ? `已保存${config.apiKeyMasked ? ` ${config.apiKeyMasked}` : ''} · 留空表示不修改`
    : backend === 'ollama'
      ? 'Ollama 无需 API Key（可选）'
      : 'sk-…（仅写入 macOS 钥匙串）';

  const activeSectionMeta = SETTINGS_SECTIONS.find((item) => item.id === settingsSection) ?? SETTINGS_SECTIONS[0]!;
  const showFooter = settingsSection === 'ai' || settingsSection === 'sync' || dirty;

  return (
    <section className="qq-settings" aria-label="系统设置">
      <header className="qq-paper__subhead">
        <div className="qq-paper__title-wrap">
          <span className="qq-paper__title-icon" aria-hidden="true">
            <Glyph name={activeSectionMeta.icon} size={17} />
          </span>
          <h1 className="qq-paper__title">{activeSectionMeta.label}</h1>
          <span className="qq-paper__title-sep qq-settings__sep" aria-hidden="true">
            ·
          </span>
          <span className="qq-paper__crumb qq-settings__crumb">{activeSectionMeta.subtitle}</span>
        </div>
        <div className="qq-paper__actions">
          <button type="button" className="qq-btn qq-btn--ghost qq-btn--sm" onClick={() => void refreshAll()} title="重新读取健康状态、配置与同步记录">
            <Glyph name="refresh" size={13} />
            <span>刷新状态</span>
          </button>
        </div>
      </header>

      <nav className="qq-settings__tabs" role="tablist" aria-label="设置分类">
        {SETTINGS_SECTIONS.map((tab) => {
          const active = settingsSection === tab.id;
          return (
            <button
              key={tab.id}
              type="button"
              role="tab"
              aria-selected={active}
              data-settings-tab={tab.id}
              className={`qq-settings__tab${active ? ' is-active' : ''}`}
              onClick={() => setSettingsSection(tab.id)}
            >
              <Glyph name={tab.icon} size={13} />
              <span>{tab.label}</span>
            </button>
          );
        })}
      </nav>

      <div className="qq-settings__scroll">
        {!connected && providerMode === 'live' ? (
          <div className="qq-banner qq-banner--offline qq-banner--inline" role="alert">
            <span className="qq-banner__badge">离线</span>
            <span className="qq-banner__text">{connectionError ?? '核心服务未连接，部分设置暂时无法读取。'}</span>
          </div>
        ) : null}

        {/* 1. macOS WeChat local DB — strictly read-only */}
        {settingsSection === 'wechat' ? (
        <section className="qq-card">
          <header className="qq-card__head">
            <div className="qq-card__title-group">
              <span className="qq-card__icon">
                <Glyph name="database" size={17} />
              </span>
              <div>
                <h2 className="qq-card__title">微信本地数据库（只读）</h2>
                <p className="qq-card__sub">复制到临时快照后只读解密；绝不修改微信文件、绝不发送消息</p>
              </div>
            </div>
            <span className="qq-pill-tag qq-pill-tag--safe">
              <Glyph name="shield" size={12} />
              安全只读
            </span>
          </header>
          <div className="qq-card__body">
            <dl className="qq-info-grid">
              <div>
                <dt>当前账号</dt>
                <dd title={wechat?.accountWxid ? 'wxid 已脱敏显示' : undefined}>{maskWxid(wechat?.accountWxid || health?.accountWxid || '')}</dd>
              </div>
              <div>
                <dt>微信状态</dt>
                <dd className={wechat?.wechatReady || health?.wechatReady ? 'ok' : 'warn'}>
                  {wechat?.wechatReady || health?.wechatReady ? '就绪 · 可读取' : '未就绪'}
                </dd>
              </div>
              <div>
                <dt>已存密钥</dt>
                <dd>{wechat?.keysCount ?? health?.keysCount ?? 0} 把</dd>
              </div>
              <div>
                <dt>已解密数据库</dt>
                <dd>{wechat?.decryptedDbs ?? health?.decryptedDbs ?? 0} 个</dd>
              </div>
            </dl>
            {wechat?.dbDir ? (
              <div className="qq-path-line" title={wechat.dbDir}>
                <Glyph name="folder" size={13} />
                <span className="qq-path-line__text">{wechat.dbDir}</span>
              </div>
            ) : null}

            {wechat && wechat.keys.length > 0 ? (
              <details className="qq-key-details">
                <summary className="qq-key-details__summary">
                  <Glyph name="key" size={12} />
                  <span>查看 {wechat.keys.length} 把数据库密钥掩码明细</span>
                  <span className="qq-key-details__hint">点击展开 / 收起</span>
                </summary>
                <div className="qq-key-table" role="table" aria-label="已保存的数据库密钥（预览）">
                  <div className="qq-key-table__row qq-key-table__row--head" role="row">
                    <span role="columnheader">数据库</span>
                    <span role="columnheader">密钥掩码预览</span>
                  </div>
                  {wechat.keys.slice(0, 8).map((item) => (
                    <div className="qq-key-table__row" role="row" key={`${item.db}-${item.preview}`}>
                      <span role="cell" className="qq-key-table__db">
                        {item.db}
                      </span>
                      <span role="cell" className="qq-key-table__mask">
                        {item.preview || '已保存在钥匙串'}
                      </span>
                    </div>
                  ))}
                </div>
              </details>
            ) : null}

            <details className="qq-key-details">
              <summary className="qq-key-details__summary">
                <Glyph name="key" size={12} />
                <span className="qq-image-key-summary__label">微信 4.x V2 图片密钥（可选 · 用于查看原图与识图）</span>
                <span className={`qq-image-key-status${wechat?.imageKeySet ? ' is-set' : ''}`}>
                  {wechat?.imageKeySet
                    ? `已存钥匙串${wechat.imageKeyMasked ? ` · ${wechat.imageKeyMasked}` : ''}`
                    : '未配置'}
                </span>
              </summary>
              <div className="qq-image-key-panel">
                <div className="qq-field">
                  <label htmlFor="wx-image-key">V2 图片密钥（仅写入 macOS 钥匙串，不回显）</label>
                  <input
                    id="wx-image-key"
                    className="qq-input qq-input--mono"
                    type="password"
                    value={imageKeyInput}
                    onChange={(event) => {
                      setImageKeyInput(event.target.value);
                      setImageKeyError(null);
                      setImageKeyMessage(null);
                    }}
                    placeholder="粘贴微信 4.x V2 图片 AES 密钥（仅写入钥匙串，不回显）"
                    autoComplete="off"
                    spellCheck={false}
                    maxLength={256}
                  />
                </div>
                <div className="qq-image-key-panel__actions">
                  <button
                    type="button"
                    className="qq-btn qq-btn--primary qq-btn--sm"
                    disabled={imageKeySaving}
                    onClick={() => void handleAutoDeriveImageKey()}
                    title="离线只读自动识别 V2 图片密钥，无需 sudo 或 root"
                  >
                    <Glyph name="sparkle" size={12} />
                    <span>{imageKeySaving ? '识别中…' : '自动识别（免 sudo）'}</span>
                  </button>
                  <button
                    type="button"
                    className="qq-btn qq-btn--sm"
                    disabled={imageKeySaving || imageKeyInput.trim() === ''}
                    onClick={() => void handleSaveImageKey()}
                  >
                    <Glyph name="lock" size={12} />
                    <span>{imageKeySaving ? '校验中…' : '校验并保存图片密钥'}</span>
                  </button>
                  <button
                    type="button"
                    className="qq-btn qq-btn--ghost qq-btn--sm"
                    onClick={() => {
                      setImageKeyInput('');
                      setImageKeyError(null);
                      setImageKeyMessage(null);
                    }}
                  >
                    清空
                  </button>
                </div>
                {imageKeyError ? (
                  <p className="qq-form-error" role="alert">
                    {imageKeyError}
                  </p>
                ) : imageKeyMessage ? (
                  <p className="qq-form-success" role="status">
                    {imageKeyMessage}
                  </p>
                ) : (
                  <p className="qq-form-hint">
                    密钥会先对照本机 V2 .dat 样本校验，通过后仅保存到 macOS 钥匙串；界面与日志只显示掩码。
                    {wechat?.attachDirPresent === false ? ' 未检测到本机微信附件目录，将仅保存密钥。' : ''}
                  </p>
                )}
              </div>
            </details>

            <div className="qq-card__actions">
              <button type="button" className="qq-btn qq-btn--primary" disabled={wechatBusy} onClick={() => void decryptWechat(false)}>
                <Glyph name="database" size={14} />
                <span>{wechatBusy ? '处理中…' : '立即增量解密'}</span>
              </button>
              <button type="button" className="qq-btn" disabled={wechatBusy} onClick={() => void decryptWechat(true)}>
                <Glyph name="refresh" size={13} />
                <span>强制重新解密</span>
              </button>
              <button type="button" className="qq-btn" disabled={wechatBusy} onClick={() => void importLegacyKeys()}>
                <Glyph name="key" size={14} />
                <span>导入旧版密钥</span>
              </button>
              <button
                type="button"
                className={`qq-btn${keyFormOpen ? ' is-active' : ''}`}
                disabled={wechatBusy}
                onClick={() => {
                  setKeyFormOpen((value) => !value);
                  setKeyError(null);
                }}
              >
                <Glyph name="lock" size={13} />
                <span>{keyFormOpen ? '收起录入' : '手动录入密钥'}</span>
              </button>
            </div>

            {keyFormOpen ? (
              <div className="qq-subform">
                <div className="qq-field">
                  <label htmlFor="wx-key-hex">数据库密钥（64 位十六进制）</label>
                  <input
                    id="wx-key-hex"
                    className="qq-input qq-input--mono"
                    type="password"
                    value={keyHex}
                    onChange={(event) => setKeyHex(event.target.value)}
                    placeholder="粘贴 64 位 hex 密钥（仅写入 macOS 钥匙串，不回显）"
                    autoComplete="off"
                    spellCheck={false}
                    maxLength={128}
                  />
                </div>
                <div className="qq-field qq-field--narrow">
                  <label htmlFor="wx-key-wxid">wxid（可选）</label>
                  <input
                    id="wx-key-wxid"
                    className="qq-input"
                    type="text"
                    value={wxid}
                    onChange={(event) => setWxid(event.target.value)}
                    placeholder="如 wxid_xxx"
                    autoComplete="off"
                    spellCheck={false}
                    maxLength={64}
                  />
                </div>
                <div className="qq-subform__actions">
                  <button type="button" className="qq-btn qq-btn--primary" disabled={keySaving || keyHex.trim() === ''} onClick={() => void handleAddKey()}>
                    {keySaving ? '校验中…' : '校验并保存密钥'}
                  </button>
                  <button
                    type="button"
                    className="qq-btn qq-btn--ghost"
                    onClick={() => {
                      setKeyHex('');
                      setWxid('');
                      setKeyError(null);
                    }}
                  >
                    清空
                  </button>
                </div>
                {keyError ? (
                  <p className="qq-form-error" role="alert">
                    {keyError}
                  </p>
                ) : (
                  <p className="qq-form-hint">密钥会先对照数据库第 1 页做 HMAC 校验，通过后保存到 macOS 钥匙串；界面与日志只显示掩码。</p>
                )}
              </div>
            ) : null}
          </div>
        </section>
        ) : null}

        {/* 2. AI engine */}
        {settingsSection === 'ai' ? (
        <section className="qq-card">
          <header className="qq-card__head">
            <div className="qq-card__title-group">
              <span className="qq-card__icon">
                <Glyph name="bot" size={17} />
              </span>
              <div>
                <h2 className="qq-card__title">AI 模型与提取配置</h2>
                <p className="qq-card__sub">统一支持本地 Ollama、DeepSeek 与任意 OpenAI 兼容接口</p>
              </div>
            </div>
            {config?.apiKeySet ? (
              <span className="qq-pill-tag qq-pill-tag--ok">
                <Glyph name="lock" size={11} />
                API Key 已存钥匙串
              </span>
            ) : (
              <span className="qq-pill-tag">未保存 API Key</span>
            )}
          </header>
          <div className="qq-card__body">
            <div className="qq-backend-grid" role="radiogroup" aria-label="AI 后端">
              {BACKENDS.map((item) => {
                const active = backend === item.id;
                return (
                  <button
                    key={item.id}
                    type="button"
                    role="radio"
                    aria-checked={active}
                    className={`qq-backend${active ? ' is-active' : ''}`}
                    onClick={() => handleBackendChange(item.id)}
                  >
                    <span className="qq-backend__radio" aria-hidden="true" />
                    <span className="qq-backend__name">{item.name}</span>
                    <span className="qq-backend__desc">{item.desc}</span>
                  </button>
                );
              })}
            </div>

            <div className="qq-form-grid">
              <div className="qq-field">
                <label htmlFor="llm-model">模型名称</label>
                <input
                  id="llm-model"
                  className="qq-input"
                  type="text"
                  value={model}
                  onChange={(event) => setModel(event.target.value)}
                  placeholder="如 qwen2.5:14b / deepseek-chat"
                  spellCheck={false}
                />
              </div>
              <div className="qq-field">
                <label htmlFor="llm-base-url">Base URL</label>
                <input
                  id="llm-base-url"
                  className="qq-input"
                  type="text"
                  value={baseUrl}
                  onChange={(event) => setBaseUrl(event.target.value)}
                  placeholder="如 http://127.0.0.1:11434"
                  spellCheck={false}
                />
              </div>
              <div className="qq-field qq-field--full">
                <label htmlFor="llm-api-key">API Key {backend === 'ollama' ? '（Ollama 可留空）' : ''}</label>
                <input
                  id="llm-api-key"
                  className="qq-input qq-input--mono"
                  type="password"
                  value={apiKeyInput}
                  onChange={(event) => setApiKeyInput(event.target.value)}
                  placeholder={apiKeyPlaceholder}
                  autoComplete="new-password"
                  spellCheck={false}
                  maxLength={256}
                />
                <p className="qq-form-hint">API Key 仅通过 PUT /v1/config 写入 macOS 钥匙串；GET 仅返回掩码，不会回显明文。</p>
              </div>
            </div>

            <div className="qq-card__actions">
              <button type="button" className="qq-btn" disabled={testingLlm} onClick={() => void handleTestLlm()}>
                <Glyph name="sparkle" size={14} />
                <span>{testingLlm ? '测试中…' : '测试连接'}</span>
              </button>
              <span className="qq-form-hint qq-form-hint--inline">测试使用已保存的配置；修改后请点击下方「保存配置」。</span>
            </div>

            {llmTest ? (
              <div className={`qq-test-result${llmTest.ok ? ' is-ok' : ' is-fail'}`} role="status">
                <Glyph name={llmTest.ok ? 'done' : 'expired'} size={15} />
                <span>
                  {llmTest.ok
                    ? `连接成功 · ${llmTest.model ?? '模型'} · ${formatLatency(llmTest.latencyMs)}${llmTest.message ? ` · ${llmTest.message}` : ''}`
                    : `连接失败 · ${llmTest.error ?? '未知错误'}`}
                </span>
              </div>
            ) : null}

            <div className="qq-extract-box">
              <div className="qq-extract-box__row">
                <div className="qq-extract-box__label">
                  <strong>
                    <Glyph name="sparkle" size={13} />
                    AI 提取严格度
                  </strong>
                  <span className="qq-form-hint">控制 AI 从微信群消息中识别待办时的保守程度</span>
                </div>
                <div className="qq-seg qq-seg--strictness" role="radiogroup" aria-label="提取严格度">
                  {STRICTNESS_OPTIONS.map((option) => {
                    const active = extractStrictness === option.id;
                    return (
                      <button
                        key={option.id}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        title={option.hint}
                        className={`qq-seg__btn${active ? ' is-active' : ''}`}
                        onClick={() => setExtractStrictness(option.id)}
                      >
                        {option.label}
                      </button>
                    );
                  })}
                </div>
              </div>

              <div className="qq-extract-box__row qq-extract-box__row--stack">
                <div className="qq-extract-box__label">
                  <strong>自定义降噪关键词</strong>
                  <span className="qq-form-hint">消息包含这些关键词时不再自动提取为待办；输入后按回车添加</span>
                </div>
                <div className="qq-keyword-editor">
                  <div className="qq-chips qq-chips--keywords" aria-label="自定义降噪关键词">
                    {noiseKeywords.length > 0 ? (
                      noiseKeywords.map((keyword) => (
                        <span key={keyword} className="qq-chip qq-chip--keyword">
                          <span className="qq-chip__name">{keyword}</span>
                          <button
                            type="button"
                            className="qq-chip__remove"
                            aria-label={`移除关键词：${keyword}`}
                            title={`移除关键词：${keyword}`}
                            onClick={() => handleRemoveNoiseKeyword(keyword)}
                          >
                            ×
                          </button>
                        </span>
                      ))
                    ) : (
                      <span className="qq-form-hint">尚未设置降噪关键词（如：打卡 / 接龙）。</span>
                    )}
                  </div>
                  <input
                    className="qq-input qq-keyword-input"
                    type="text"
                    value={noiseInput}
                    onChange={(event) => setNoiseInput(event.target.value)}
                    onKeyDown={handleNoiseInputKeyDown}
                    onCompositionStart={() => {
                      noiseComposingRef.current = true;
                    }}
                    onCompositionEnd={() => {
                      noiseComposingRef.current = false;
                    }}
                    placeholder="添加降噪关键词，如：打卡 / 接龙，回车添加"
                    aria-label="添加降噪关键词"
                    maxLength={40}
                    autoComplete="off"
                    spellCheck={false}
                  />
                </div>
              </div>
            </div>

            <div className="qq-extract-box qq-self-alias-box">
              <div className="qq-extract-box__row qq-extract-box__row--stack">
                <div className="qq-extract-box__label">
                  <label className="qq-self-alias-label" htmlFor="llm-self-aliases">
                    <Glyph name="chat" size={13} />
                    我的自定义称呼
                  </label>
                  <span className="qq-form-hint">用于群聊识别未 @ 的点名，优先于微信昵称自动合并；仅本地生效。</span>
                </div>
                <textarea
                  id="llm-self-aliases"
                  className="qq-input qq-textarea qq-self-alias-input"
                  rows={2}
                  value={selfAliasesText}
                  onChange={(event) => setSelfAliasesText(event.target.value)}
                  placeholder="例如：蒋工, 小蒋（逗号或换行分隔，最多 16 个）"
                  autoComplete="off"
                  spellCheck={false}
                />
              </div>
            </div>

            <div className="qq-extract-box qq-vision-box" aria-label="多模态识图提待办">
              <div className="qq-extract-box__row">
                <div className="qq-extract-box__label">
                  <strong>
                    <Glyph name="sparkle" size={13} />
                    多模态识图提待办（实验性 · 默认关闭）
                  </strong>
                  <span className="qq-form-hint">开启后同步时自动识别微信群日程/会议截图（需模型支持多模态视觉）</span>
                </div>
                <label className="qq-inline-switch">
                  <span>启用识图提取</span>
                  <Switch checked={visionEnabled} onChange={setVisionEnabled} label="启用识图提取" />
                </label>
              </div>
              {visionEnabled ? (
                <div className="qq-form-grid qq-vision-box__grid">
                  <div className="qq-field">
                    <label htmlFor="llm-vision-model">识图模型（可选，留空复用主模型）</label>
                    <input
                      id="llm-vision-model"
                      className="qq-input"
                      type="text"
                      value={visionModel}
                      onChange={(event) => setVisionModel(event.target.value)}
                      placeholder="如 qwen2.5vl:7b / gpt-4o-mini"
                      spellCheck={false}
                    />
                  </div>
                  <div className="qq-field">
                    <label htmlFor="llm-vision-max">单次同步最多识图数（1–20）</label>
                    <input
                      id="llm-vision-max"
                      className="qq-input"
                      type="number"
                      min={1}
                      max={20}
                      value={visionMaxImagesPerSync}
                      onChange={(event) => setVisionMaxImagesPerSync(Number(event.target.value))}
                    />
                  </div>
                </div>
              ) : null}
            </div>

            <div className="qq-extract-box qq-attachment-box" aria-label="附件正文抽取">
              <div className="qq-extract-box__row">
                <div className="qq-extract-box__label">
                  <strong>
                    <Glyph name="file" size={13} />
                    附件正文抽取（DOCX / XLSX / 文本 PDF）
                  </strong>
                  <span className="qq-form-hint">
                    自动从本机微信已下载的 Word / Excel / 文本 PDF 附件中抽取关键摘要与截止时间（单文件 ≤ 8 MiB，纯本地只读；加密或扫描 PDF 自动跳过）
                  </span>
                </div>
                <label className="qq-inline-switch">
                  <span>启用附件抽取</span>
                  <Switch
                    checked={attachmentExtractEnabled}
                    onChange={setAttachmentExtractEnabled}
                    label="启用附件正文抽取"
                  />
                </label>
              </div>
            </div>
          </div>
        </section>
        ) : null}

        {/* 3. Sync policy + 4. Sync runs */}
        {settingsSection === 'sync' ? (
        <>
        <section className="qq-card">
          <header className="qq-card__head">
            <div className="qq-card__title-group">
              <span className="qq-card__icon">
                <Glyph name="rescan" size={17} />
              </span>
              <div>
                <h2 className="qq-card__title">同步策略</h2>
                <p className="qq-card__sub">后台按间隔增量同步；免打扰时段静默跳过；仅扫描指定会话白名单</p>
              </div>
            </div>
            <label className="qq-inline-switch">
              <span>启用自动同步</span>
              <Switch checked={enabled} onChange={setEnabled} label="启用自动同步" />
            </label>
          </header>
          <div className="qq-card__body">
            <div className="qq-form-grid qq-form-grid--3">
              <div className="qq-field">
                <label htmlFor="sync-interval">同步间隔（分钟）</label>
                <input
                  id="sync-interval"
                  className="qq-input"
                  type="number"
                  min={1}
                  max={1440}
                  value={intervalMinutes}
                  onChange={(event) => setIntervalMinutes(Number(event.target.value))}
                />
              </div>
              <div className="qq-field">
                <label htmlFor="sync-quiet-start">免打扰开始</label>
                <input id="sync-quiet-start" className="qq-input" type="time" value={quietStart} onChange={(event) => setQuietStart(event.target.value)} />
              </div>
              <div className="qq-field">
                <label htmlFor="sync-quiet-end">免打扰结束</label>
                <input id="sync-quiet-end" className="qq-input" type="time" value={quietEnd} onChange={(event) => setQuietEnd(event.target.value)} />
              </div>
              <div className="qq-field">
                <label htmlFor="sync-max-sessions">单次最多扫描会话数</label>
                <input
                  id="sync-max-sessions"
                  className="qq-input"
                  type="number"
                  min={1}
                  max={200}
                  value={maxSessions}
                  onChange={(event) => setMaxSessions(Number(event.target.value))}
                />
              </div>
              <div className="qq-field qq-field--span2">
                <label htmlFor="sync-watch">监听会话白名单（每行一个群名 / 会话名）</label>
                <textarea
                  id="sync-watch"
                  className="qq-input qq-textarea"
                  rows={3}
                  value={watchText}
                  onChange={(event) => setWatchText(event.target.value)}
                  placeholder="留空表示自动选择最近活跃会话；每行一个群名，如：项目交付群"
                  spellCheck={false}
                />
              </div>
              <div className="qq-field qq-field--full">
                <label htmlFor="sync-ignore">忽略会话黑名单（每行一个群名 / 会话名）</label>
                <textarea
                  id="sync-ignore"
                  className="qq-input qq-textarea"
                  rows={2}
                  value={ignoreText}
                  onChange={(event) => setIgnoreText(event.target.value)}
                  placeholder="黑名单会话不会参与同步与提醒；每行一个群名，如：家庭群"
                  spellCheck={false}
                />
              </div>
            </div>

            <div className="qq-chip-row">
              <div className="qq-chips-label">已关注会话（白名单）· {watchList.length}</div>
              {watchList.length > 0 ? (
                <div className="qq-chips" aria-label="已关注会话">
                  {watchList.map((name) => (
                    <span key={name} className="qq-chip qq-chip--watch">
                      <span className="qq-chip__name">{name}</span>
                      <button
                        type="button"
                        className="qq-chip__remove"
                        aria-label={`移除关注：${name}`}
                        title={`移除关注：${name}`}
                        onClick={() => handleRemoveWatch(name)}
                      >
                        ×
                      </button>
                    </span>
                  ))}
                </div>
              ) : (
                <span className="qq-form-hint">尚未关注任何会话；留空表示自动扫描最近活跃会话。</span>
              )}
            </div>

            <div className="qq-chip-row">
              <div className="qq-chips-label">已屏蔽会话（黑名单）· {ignoreList.length}</div>
              {ignoreList.length > 0 ? (
                <div className="qq-chips" aria-label="已屏蔽会话">
                  {ignoreList.map((name) => (
                    <span key={name} className="qq-chip qq-chip--ignore">
                      <span className="qq-chip__name">{name}</span>
                      <button
                        type="button"
                        className="qq-chip__remove"
                        aria-label={`取消屏蔽：${name}`}
                        title={`取消屏蔽：${name}`}
                        onClick={() => handleRemoveIgnore(name)}
                      >
                        ×
                      </button>
                    </span>
                  ))}
                </div>
              ) : (
                <span className="qq-form-hint">尚未屏蔽任何会话。</span>
              )}
            </div>

            <div className="qq-chip-row qq-chip-row--mention">
              <div className="qq-chips-label">仅响应 @我 / 我参与的群聊（{mentionOnlyList.length}）</div>
              {mentionOnlyList.length > 0 ? (
                <div className="qq-chips" aria-label="仅响应 @我 / 我参与的群聊">
                  {mentionOnlyList.map((talker) => {
                    const displayName = wechatSessionNames.get(talker) ?? talker;
                    return (
                      <span key={talker} className="qq-chip qq-chip--mention" data-mention-talker={talker}>
                        <span className="qq-chip__name" title={`${displayName} · ${talker}`}>
                          {displayName}
                        </span>
                        <button
                          type="button"
                          className="qq-chip__remove"
                          aria-label={`移除仅 @我：${displayName}`}
                          title={`移除仅 @我：${displayName}（${talker}）`}
                          onClick={() => handleRemoveMentionOnly(talker)}
                        >
                          ×
                        </button>
                      </span>
                    );
                  })}
                </div>
              ) : (
                <span className="qq-form-hint">尚未设置仅 @我 的群聊；在下方会话列表点击群聊行的「仅 @我」即可开启。</span>
              )}
              <p className="qq-form-hint">
                多厂商大项目群推荐开启：仅当群内 @我、@所有人、我发言或命中自定义称呼时才提炼新待办。
              </p>
            </div>

            <div className="qq-session-picker" aria-label="从微信会话选择">
              <div className="qq-session-picker__head">
                <div className="qq-session-picker__title">
                  <Glyph name="wechat" size={15} />
                  <strong>从微信会话选择</strong>
                  <span>一键加入关注白名单或屏蔽黑名单，保存后生效</span>
                </div>
                <button
                  type="button"
                  className="qq-btn qq-btn--ghost qq-btn--sm"
                  disabled={sessionsLoading}
                  onClick={() => void refreshWechatSessions({ limit: 80 })}
                  title="重新读取微信会话列表（GET /v1/wechat/sessions?limit=80）"
                >
                  <Glyph name="refresh" size={12} className={sessionsLoading ? 'qq-spin' : undefined} />
                  <span>{sessionsLoading ? '读取中…' : '刷新会话'}</span>
                </button>
              </div>
              <div className="qq-session-picker__controls">
                <label className="qq-search qq-session-picker__search">
                  <Glyph name="search" size={13} className="qq-search__icon" />
                  <input
                    type="search"
                    className="qq-search__input"
                    value={sessionQuery}
                    onChange={(event) => setSessionQuery(event.target.value)}
                    placeholder="搜索会话 / 群名 / talker…"
                    aria-label="搜索微信会话"
                    spellCheck={false}
                  />
                </label>
                <label className="qq-inline-switch">
                  <span>仅看群聊</span>
                  <Switch checked={groupsOnly} onChange={setGroupsOnly} label="仅看群聊" />
                </label>
              </div>

              {sessionsLoading && wechatSessions.length === 0 ? (
                <div className="qq-session-picker__state" role="status">
                  <Glyph name="sync" size={14} className="qq-spin" />
                  正在读取微信会话…
                </div>
              ) : sessionsError ? (
                <div className="qq-session-picker__state is-error" role="alert">
                  <span>读取会话失败：{sessionsError}</span>
                  <button type="button" className="qq-link-btn" onClick={() => void refreshWechatSessions({ limit: 80 })}>
                    重试
                  </button>
                </div>
              ) : !sessionsAvailable ? (
                <div className="qq-session-picker__state">
                  暂不可读取微信会话：请先完成只读解密，或确认微信数据库已就绪。
                </div>
              ) : visibleSessions.length === 0 ? (
                <div className="qq-session-picker__state">
                  {wechatSessions.length === 0 ? '没有可显示的微信会话' : '当前筛选下没有匹配的会话'}
                </div>
              ) : (
                <div className="qq-session-list" role="list" aria-label="微信会话列表">
                  {visibleSessions.map((session) => {
                    const name = session.name || session.talker;
                    const watching = watchList.includes(name);
                    const ignoring = ignoreList.includes(name);
                    const mentionOnly = session.isGroup && session.talker !== '' && mentionOnlyList.includes(session.talker);
                    return (
                      <div
                        key={session.talker || name}
                        className={`qq-session-row${watching ? ' is-watching' : ''}${ignoring ? ' is-ignored' : ''}${mentionOnly ? ' is-mention-only' : ''}`}
                        role="listitem"
                        data-session-name={name}
                        data-session-talker={session.talker}
                      >
                        <span className={`qq-session-row__avatar${session.isGroup ? ' is-group' : ''}`} aria-hidden="true">
                          {session.isGroup ? '群' : '友'}
                        </span>
                        <span className="qq-session-row__main">
                          <span className="qq-session-row__name" title={session.name || session.talker}>
                            {name}
                          </span>
                          <span className="qq-session-row__meta">
                            <span className={`qq-session-tag${session.isGroup ? ' is-group' : ''}`}>
                              {session.isGroup ? '群聊' : '私聊'}
                            </span>
                            {session.unread > 0 ? (
                              <span className="qq-session-row__unread" title={`未读 ${session.unread} 条`}>
                                {session.unread}
                              </span>
                            ) : null}
                            {session.lastTimeIso ? (
                              <span className="qq-session-row__time">{formatRelativeTime(session.lastTimeIso, now)}</span>
                            ) : null}
                            {session.talker ? <span className="qq-session-row__talker">{session.talker}</span> : null}
                          </span>
                        </span>
                        <span className="qq-session-row__actions">
                          <button
                            type="button"
                            className={`qq-btn qq-btn--sm qq-session-btn qq-session-btn--watch${watching ? ' is-active' : ''}`}
                            aria-pressed={watching}
                            title={watching ? `取消关注：${name}` : `关注会话：${name}`}
                            onClick={() => handleToggleWatchSession(name)}
                          >
                            + 关注
                          </button>
                          <button
                            type="button"
                            className={`qq-btn qq-btn--sm qq-session-btn qq-session-btn--ignore${ignoring ? ' is-active' : ''}`}
                            aria-pressed={ignoring}
                            title={ignoring ? `取消屏蔽：${name}` : `屏蔽会话：${name}`}
                            onClick={() => handleToggleIgnoreSession(name, session.talker)}
                          >
                            屏蔽
                          </button>
                          {session.isGroup ? (
                            <button
                              type="button"
                              className={`qq-btn qq-btn--sm qq-session-btn qq-session-btn--mention${mentionOnly ? ' is-active' : ''}`}
                              aria-pressed={mentionOnly}
                              title={
                                mentionOnly
                                  ? `关闭仅 @我：${name}`
                                  : `仅 @我：仅在群内 @我 / @所有人 / 我发言或命中自定义称呼时提炼（${name}）`
                              }
                              onClick={() => handleToggleMentionOnlySession(session.talker, name)}
                            >
                              仅 @我
                            </button>
                          ) : null}
                        </span>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>

            <div className="qq-notify-row">
              <div className="qq-notify-row__text">
                <strong>
                  <Glyph name="sparkle" size={13} />
                  系统通知（macOS 原生）
                </strong>
                <p className="qq-form-hint">
                  同步发现高优 / 临期微信待办时只发送 1 条系统通知，同一任务本次会话仅提醒一次。全局快捷键 ⌘⇧T 显示 / 隐藏置顶浮窗。
                </p>
              </div>
              <div className="qq-notify-row__actions">
                <label className="qq-inline-switch">
                  <span>{notificationsEnabled ? '已开启' : '已关闭'}</span>
                  <Switch checked={notificationsEnabled} onChange={setNotificationsEnabled} label="系统通知" />
                </label>
                <button
                  type="button"
                  className="qq-btn qq-btn--sm"
                  disabled={sendingTestNotification}
                  onClick={() => void sendTestNotification()}
                  title="立即发送一条 macOS 系统通知，验证通知权限"
                >
                  <Glyph name="sparkle" size={12} />
                  <span>{sendingTestNotification ? '发送中…' : '测试系统通知'}</span>
                </button>
              </div>
            </div>

            <div className="qq-notify-row qq-reminders-panel" aria-label="Apple 提醒事项单向同步">
              <div className="qq-notify-row__text">
                <strong>
                  <Glyph name="calendar" size={13} />
                  Apple 提醒事项单向同步（经 iCloud 同步 iPhone）
                </strong>
                <p className="qq-form-hint">
                  仅单向写入本机 Apple 提醒事项，经 iCloud 自动同步到 iPhone / Apple Watch，不开放任何网络端口。
                </p>
              </div>
              <div className="qq-notify-row__actions">
                <label className="qq-inline-switch">
                  <span>{remindersEnabled ? '已开启' : '已关闭'}</span>
                  <Switch checked={remindersEnabled} onChange={setRemindersEnabled} label="Apple 提醒事项单向同步" />
                </label>
              </div>
              <div className="qq-reminders-row">
                <div className="qq-field qq-reminders-row__field">
                  <label htmlFor="reminders-list-name">目标列表名称</label>
                  <input
                    id="reminders-list-name"
                    className="qq-input"
                    type="text"
                    value={remindersListName}
                    onChange={(event) => setRemindersListName(event.target.value)}
                    placeholder={DEFAULT_REMINDERS_LIST_NAME}
                    maxLength={64}
                    autoComplete="off"
                    spellCheck={false}
                  />
                </div>
                <button
                  type="button"
                  className="qq-btn qq-btn--sm qq-reminders-row__sync"
                  disabled={syncingReminders}
                  onClick={() => void handleSyncReminders()}
                  title="立即将当前待办单向同步到本机 Apple 提醒事项"
                >
                  <Glyph name="sync" size={12} className={syncingReminders ? 'qq-spin' : undefined} />
                  <span>{syncingReminders ? '同步中…' : '立即同步到提醒事项'}</span>
                </button>
              </div>
            </div>
          </div>
        </section>

        {/* 4. Sync actions + recent runs */}
        <section className="qq-card">
          <header className="qq-card__head">
            <div className="qq-card__title-group">
              <span className="qq-card__icon">
                <Glyph name="sync" size={17} />
              </span>
              <div>
                <h2 className="qq-card__title">同步记录</h2>
                <p className="qq-card__sub">手动触发增量同步或补扫最近 3 小时消息</p>
              </div>
            </div>
            <div className="qq-card__actions-right">
              <button type="button" className="qq-btn qq-btn--primary" disabled={syncing} onClick={() => void runSync('incremental')}>
                <Glyph name="sync" size={14} className={syncing ? 'qq-spin' : undefined} />
                <span>{syncing ? '同步中…' : '立即同步'}</span>
              </button>
              <button type="button" className="qq-btn" disabled={syncing} onClick={() => void runSync('rescan', 3)}>
                <Glyph name="rescan" size={14} />
                <span>补扫 3h</span>
              </button>
            </div>
          </header>
          <div className="qq-card__body">
            {syncing ? (
              <div className="qq-sync-strip" role="status" aria-live="polite">
                <Glyph name="sync" size={14} className="qq-spin" />
                <span className="qq-sync-strip__text">{syncProgress?.message ?? '正在同步…'}</span>
                <span className="qq-sync-strip__track">
                  <span className="qq-sync-strip__fill" style={{ width: `${Math.max(4, syncProgress?.percent ?? 4)}%` }} />
                </span>
                <span className="qq-sync-strip__percent">{syncProgress?.percent ?? 0}%</span>
              </div>
            ) : null}

            <div className="qq-runs-head">
              <span>最近同步记录（{sortedRuns.length}）</span>
              <button type="button" className="qq-link-btn" onClick={() => void refreshSyncRuns()}>
                <Glyph name="refresh" size={11} />
                刷新记录
              </button>
            </div>

            {sortedRuns.length === 0 ? (
              <p className="qq-empty-line">暂无同步记录，点击右上角「立即同步」开始第一次同步。</p>
            ) : (
              <ul className="qq-runs">
                {sortedRuns.slice(0, 12).map((run) => {
                  const status = runStatusInfo(run.status);
                  return (
                    <li key={run.id} className={`qq-run qq-run--${status.tone}`}>
                      <span className={`qq-run__status qq-run__status--${status.tone}`}>{status.label}</span>
                      <span className="qq-run__mode">{runModeLabel(run)}</span>
                      <span className="qq-run__time" title={run.startedAt ?? ''}>
                        {formatDateTime(run.startedAt ?? run.finishedAt)}
                      </span>
                      <span className="qq-run__stats">
                        会话 {run.sessionsScanned} · 消息 {run.messagesScanned} · 新增{' '}
                        <strong>{run.tasksCreated}</strong>
                        {run.tasksUpdated > 0 ? ` · 更新 ${run.tasksUpdated}` : ''}
                      </span>
                      <span className="qq-run__id" title={run.id}>
                        {run.id}
                      </span>
                      {run.error ? (
                        <span className="qq-run__error" title={run.error}>
                          {run.error}
                        </span>
                      ) : null}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        </section>
        </>
        ) : null}

        {/* 5. Runtime / preview switch */}
        {settingsSection === 'system' ? (
        <section className="qq-card qq-card--subtle">
          <header className="qq-card__head">
            <div className="qq-card__title-group">
              <span className="qq-card__icon">
                <Glyph name="shield" size={17} />
              </span>
              <div>
                <h2 className="qq-card__title">运行环境与数据源</h2>
                <p className="qq-card__sub">Rust 薄壳通过 0600 Unix Domain Socket 访问本地 Go 核心；不开放任何 TCP 端口</p>
              </div>
            </div>
            <span className={`qq-pill-tag${providerMode === 'mock' ? ' qq-pill-tag--mock' : connected ? ' qq-pill-tag--ok' : ' qq-pill-tag--warn'}`}>
              {providerMode === 'mock' ? 'Mock 离线预览' : connected ? '实时核心' : '核心离线'}
            </span>
          </header>
          <div className="qq-card__body">
            <dl className="qq-info-grid qq-info-grid--wide">
              <div>
                <dt>数据源</dt>
                <dd>{providerMode === 'mock' ? '内置 Mock 适配器（仅演示，不读取微信）' : 'Go 核心守护进程（真实微信本地数据）'}</dd>
              </div>
              <div>
                <dt>UDS 套接字</dt>
                <dd className="qq-mono">{hostStatus?.socketPath || '~/Library/Application Support/wx-todo-studio/core.sock'}</dd>
              </div>
              <div>
                <dt>Sidecar 状态</dt>
                <dd>{hostStatus?.sidecarState ?? (providerMode === 'mock' ? 'mock' : '检测中…')}</dd>
              </div>
              <div>
                <dt>版本</dt>
                <dd>
                  App v{hostStatus?.appVersion ?? '0.1.0'}
                  {hostStatus?.coreVersion ? ` · Core v${hostStatus.coreVersion}` : ''}
                </dd>
              </div>
            </dl>

            {previewToggleAllowed ? (
              <div className="qq-preview-row">
                <div>
                  <strong>开发预览模式（Mock 数据）</strong>
                  <p className="qq-form-hint">开启后使用内置模拟数据，便于在核心服务未启动时调试界面；所有改动仅保存在本地浏览器存储。</p>
                </div>
                <label className="qq-inline-switch">
                  <span>{providerMode === 'mock' ? '已开启' : '已关闭'}</span>
                  <Switch
                    checked={providerMode === 'mock'}
                    onChange={(next) => void setPreviewMode(next)}
                    label="切换开发预览模式"
                  />
                </label>
              </div>
            ) : (
              <p className="qq-form-hint">
                {providerMode === 'mock'
                  ? '当前构建已强制启用 Mock 预览（VITE_MOCK_CORE=1 或浏览器预览环境）。'
                  : '当前为实时模式：若核心服务未启动，界面会保持离线提示并自动重连，不会崩溃。'}
              </p>
            )}
            {health?.version ? <p className="qq-form-hint">核心版本：{health.version} · 最近同步：{health.lastSync ? formatDateTime(health.lastSync) : '尚未同步'}</p> : null}
          </div>
        </section>
        ) : null}

        <p className="qq-settings__footnote">
          <Glyph name="shield" size={12} />
          所有数据仅在本机处理；不会上传聊天内容，密钥仅保存在 macOS 钥匙串。
        </p>
      </div>

      {showFooter ? (
      <footer className="qq-settings__footer" aria-label="配置保存操作栏">
        <div className="qq-settings__footer-status">
          {formError ? (
            <p className="qq-form-error qq-settings__footer-error" role="alert">
              {formError}
            </p>
          ) : (
            <span className="qq-form-hint qq-form-hint--inline">
              {config ? (
                dirty ? (
                  <strong className="qq-dirty-flag">● 有未保存的修改</strong>
                ) : (
                  '当前配置已与核心同步'
                )
              ) : (
                '配置尚未加载'
              )}
            </span>
          )}
        </div>
        <div className="qq-card__actions-right">
          {dirty && config ? (
            <button
              type="button"
              className="qq-btn qq-btn--ghost"
              onClick={() => {
                setEnabled(config.enabled);
                setBackend(config.backend);
                setModel(config.model);
                setBaseUrl(config.baseUrl);
                setIntervalMinutes(config.intervalMinutes);
                setQuietStart(config.quietHoursStart);
                setQuietEnd(config.quietHoursEnd);
                setMaxSessions(config.maxSessions);
                setWatchText(config.watchSessions.join('\n'));
                setIgnoreText(config.ignoreSessions.join('\n'));
                setNotificationsEnabled(config.notificationsEnabled);
                setExtractStrictness(config.extractStrictness ?? 'balanced');
                setNoiseKeywords([...(config.noiseKeywords ?? [])]);
                setNoiseInput('');
                setSelfAliasesText((config.selfAliases ?? []).join('\n'));
                setMentionOnlySessions([...(config.mentionOnlySessions ?? [])]);
                setApiKeyInput('');
                setVisionEnabled(config.visionEnabled ?? false);
                setVisionModel(config.visionModel ?? '');
                setVisionMaxImagesPerSync(config.visionMaxImagesPerSync ?? 6);
                setRemindersEnabled(config.remindersEnabled ?? false);
                setRemindersListName(config.remindersListName || DEFAULT_REMINDERS_LIST_NAME);
                setAttachmentExtractEnabled(config.attachmentExtractEnabled ?? true);
                setFormError(null);
              }}
            >
              还原修改
            </button>
          ) : null}
          <button type="button" className="qq-btn qq-btn--primary" disabled={savingConfig || !dirty} onClick={() => void handleSaveConfig()}>
            <Glyph name="check" size={13} />
            <span>{savingConfig ? '保存中…' : '保存配置'}</span>
          </button>
        </div>
      </footer>
      ) : null}
    </section>
  );
}
