import { useEffect, useMemo, useRef, useState } from 'react';
import { Collapsible, usePresence, useSlidingIndicator } from '../../motion';
import {
  normalizeMentionOnlySessions,
  normalizeSelfAliases,
  normalizeSelfRoleProfile,
} from '../../api/normalize';
import type { ConfigUpdate, CoreConfig, ExtractStrictness, SyncRun } from '../../api/types';
import { useAppStore, type SettingsSection } from '../../stores/appStore';
import { supportsDismissFeedback } from '../../utils/feedback';
import { Glyph, type GlyphName } from '../../themes/qq-2007/icons';
import { formatDateTime, formatLatency, formatRelativeTime, maskWxid } from '../../utils/format';
import {
  filterWechatSessions,
  resolveSessionLabel,
  sessionListHas,
  toggleIgnoreSessionEntry,
  toggleWatchSessionEntry,
  uniqueSessionNames,
} from '../../utils/sessions';
import { useClock } from '../common/useClock';
import { TagInput } from '../common/TagInput';
import { copyTextToClipboard } from '../../utils/clipboard';
import {
  buildMcpJsonConfig,
  buildMcpSetupPrompt,
  isSafeMcpPath,
  MCP_SERVER_NAME,
} from '../../utils/mcpPrompt';

const SETTINGS_SECTIONS: Array<{ id: SettingsSection; label: string; icon: GlyphName }> = [
  { id: 'wechat', label: '微信数据', icon: 'database' },
  { id: 'ai', label: 'AI 引擎', icon: 'bot' },
  { id: 'sync', label: '同步与提醒', icon: 'sync' },
  { id: 'system', label: '系统与环境', icon: 'settings' },
];

const BACKENDS: Array<{ id: string; name: string; desc: string; defaultModel: string; defaultBaseUrl: string }> = [
  { id: 'ollama', name: 'Ollama', desc: '本地优先 · 无需 API Key', defaultModel: 'qwen2.5:14b', defaultBaseUrl: 'http://127.0.0.1:11434' },
  { id: 'deepseek', name: 'DeepSeek', desc: '云端高性价比 · 需 API Key', defaultModel: 'deepseek-chat', defaultBaseUrl: 'https://api.deepseek.com' },
  { id: 'openai_compatible', name: 'OpenAI 兼容', desc: '自定义兼容接口', defaultModel: '', defaultBaseUrl: '' },
];

const DEFAULT_BASE_URLS = new Set(BACKENDS.map((item) => item.defaultBaseUrl).filter(Boolean));
const DEFAULT_MODELS = new Set(BACKENDS.map((item) => item.defaultModel).filter(Boolean));
const STRICTNESS_OPTIONS: Array<{ id: ExtractStrictness; label: string; hint: string }> = [
  { id: 'strict', label: '严格（少误报）', hint: '只提取明确可执行的待办，适合高频群聊' },
  { id: 'balanced', label: '标准（推荐）', hint: '在误报与遗漏之间保持平衡' },
  { id: 'relaxed', label: '宽松（少遗漏）', hint: '尽量保留可能的待办，适合低噪通知群' },
];
const QUIET_HOURS: string[] = Array.from({ length: 24 }, (_, hour) => `${String(hour).padStart(2, '0')}:00`);
const HEX_KEY_RE = /^[0-9a-fA-F]{64}$/;
const DEFAULT_REMINDERS_LIST_NAME = '微信待办';
const SELF_ALIASES_MAX = 16;
const SELF_ALIAS_MAX_LENGTH = 32;
const SELF_ROLE_PROFILE_MAX = 300;

function snapWholeHour(value: string): string {
  const match = /^(\d{1,2})/.exec(value.trim());
  if (!match) return '00:00';
  const hour = Math.max(0, Math.min(23, Number(match[1])));
  return `${String(hour).padStart(2, '0')}:00`;
}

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

export interface SettingsTabProps {
  /** Direction of the view-switch cross-glide (`forward` when entering, `back` when returning). */
  viewDirection?: 'forward' | 'back';
}

/** Settings & Sync tab: macOS read-only DB panel, AI backend, sync policy, runs log. */
export function SettingsTab({ viewDirection = 'forward' }: SettingsTabProps = {}) {
  const now = useClock(30_000);
  const viewPresence = usePresence(true, { exitMs: 180 });
  const tabsRef = useRef<HTMLElement | null>(null);
  const settingsSection = useAppStore((state) => state.settingsSection);
  const setSettingsSection = useAppStore((state) => state.setSettingsSection);
  const config = useAppStore((state) => state.config);
  const health = useAppStore((state) => state.health);
  const feedbackTotal = useAppStore((state) => state.feedbackTotal);
  const openFeedbackManager = useAppStore((state) => state.openFeedbackManager);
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

  const tabIndicator = useSlidingIndicator<HTMLSpanElement>(tabsRef, settingsSection);

  // Form state mirrors the saved config; API key input stays local-only and is cleared after save.
  const [enabled, setEnabled] = useState(true);
  const [backend, setBackend] = useState<string>('ollama');
  const [model, setModel] = useState('');
  const [baseUrl, setBaseUrl] = useState('');
  const [intervalMinutes, setIntervalMinutes] = useState(15);
  const [quietStart, setQuietStart] = useState('23:00');
  const [quietEnd, setQuietEnd] = useState('08:00');
  const [maxSessions, setMaxSessions] = useState(30);
  const [watchSessions, setWatchSessions] = useState<string[]>([]);
  const [ignoreSessions, setIgnoreSessions] = useState<string[]>([]);
  const [notificationsEnabled, setNotificationsEnabled] = useState(true);
  const [extractStrictness, setExtractStrictness] = useState<ExtractStrictness>('balanced');
  const [noiseKeywords, setNoiseKeywords] = useState<string[]>([]);
  const [noiseInput, setNoiseInput] = useState('');
  const [selfAliases, setSelfAliases] = useState<string[]>([]);
  const [selfAliasInput, setSelfAliasInput] = useState('');
  const [selfRoleProfile, setSelfRoleProfile] = useState('');
  const roleComposingRef = useRef(false);
  const [mentionOnlySessions, setMentionOnlySessions] = useState<string[]>([]);
  const [apiKeyInput, setApiKeyInput] = useState('');
  const [submittingConfig, setSubmittingConfig] = useState(false);
  const [visionEnabled, setVisionEnabled] = useState(false);
  const [visionModel, setVisionModel] = useState('');
  const [visionMaxImagesPerSync, setVisionMaxImagesPerSync] = useState(6);
  const [attachmentExtractEnabled, setAttachmentExtractEnabled] = useState(true);
  const visionComposingRef = useRef(false);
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
  const [copiedMcpPrompt, setCopiedMcpPrompt] = useState(false);
  const [copiedMcpJson, setCopiedMcpJson] = useState(false);
  const mcpCopyTimersRef = useRef<{
    prompt: ReturnType<typeof setTimeout> | null;
    json: ReturnType<typeof setTimeout> | null;
  }>({ prompt: null, json: null });
  const mcpMountedRef = useRef(true);

  useEffect(() => {
    mcpMountedRef.current = true;
    const timers = mcpCopyTimersRef.current;
    return () => {
      mcpMountedRef.current = false;
      if (timers.prompt) clearTimeout(timers.prompt);
      if (timers.json) clearTimeout(timers.json);
      timers.prompt = null;
      timers.json = null;
    };
  }, []);

  const hydratedRef = useRef(false);
  const dirtyRef = useRef(false);

  function applyConfigToForm(cfg: CoreConfig): void {
    setEnabled(cfg.enabled);
    setBackend(cfg.backend);
    setModel(cfg.model);
    setBaseUrl(cfg.baseUrl);
    setIntervalMinutes(cfg.intervalMinutes);
    setQuietStart(snapWholeHour(cfg.quietHoursStart));
    setQuietEnd(snapWholeHour(cfg.quietHoursEnd));
    setMaxSessions(cfg.maxSessions);
    setWatchSessions([...(cfg.watchSessions ?? [])]);
    setIgnoreSessions([...(cfg.ignoreSessions ?? [])]);
    setNotificationsEnabled(cfg.notificationsEnabled);
    setExtractStrictness(cfg.extractStrictness ?? 'balanced');
    setNoiseKeywords([...(cfg.noiseKeywords ?? [])]);
    setNoiseInput('');
    setSelfAliases([...(cfg.selfAliases ?? [])]);
    setSelfAliasInput('');
    setSelfRoleProfile(cfg.selfRoleProfile ?? '');
    setMentionOnlySessions([...(cfg.mentionOnlySessions ?? [])]);
    setApiKeyInput('');
    setVisionEnabled(cfg.visionEnabled ?? false);
    setVisionModel(cfg.visionModel ?? '');
    setVisionMaxImagesPerSync(cfg.visionMaxImagesPerSync ?? 6);
    setRemindersEnabled(cfg.remindersEnabled ?? false);
    setRemindersListName(cfg.remindersListName || DEFAULT_REMINDERS_LIST_NAME);
    setAttachmentExtractEnabled(cfg.attachmentExtractEnabled ?? true);
  }

  useEffect(() => {
    if (!config) return;
    // Preserve unsaved form edits when a background config refresh supplies a new object.
    if (hydratedRef.current && dirtyRef.current) return;
    applyConfigToForm(config);
    hydratedRef.current = true;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [config]);

  useEffect(() => {
    void refreshWechatSessions({ limit: 80 });
  }, [refreshWechatSessions]);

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
      snapWholeHour(quietStart) !== snapWholeHour(config.quietHoursStart) ||
      snapWholeHour(quietEnd) !== snapWholeHour(config.quietHoursEnd) ||
      maxSessions !== config.maxSessions ||
      !sameList(watchSessions, config.watchSessions) ||
      !sameList(ignoreSessions, config.ignoreSessions) ||
      notificationsEnabled !== config.notificationsEnabled ||
      extractStrictness !== (config.extractStrictness ?? 'balanced') ||
      !sameList(noiseKeywords, config.noiseKeywords ?? []) ||
      !sameList(selfAliases, config.selfAliases ?? []) ||
      !sameList(mentionOnlyList, config.mentionOnlySessions ?? []) ||
      selfRoleProfile.trim() !== (config.selfRoleProfile ?? '') ||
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
    watchSessions,
    ignoreSessions,
    notificationsEnabled,
    extractStrictness,
    noiseKeywords,
    selfAliases,
    mentionOnlyList,
    selfRoleProfile,
    visionEnabled,
    visionModel,
    visionMaxImagesPerSync,
    remindersEnabled,
    remindersListName,
    attachmentExtractEnabled,
    apiKeyInput,
  ]);
  dirtyRef.current = dirty;

  const handleToggleWatchSession = (name: string | undefined, talker?: string): void => {
    const next = toggleWatchSessionEntry(watchSessions, ignoreSessions, talker, name);
    setWatchSessions(next.watch);
    setIgnoreSessions(next.ignore);
  };

  const handleToggleIgnoreSession = (name: string | undefined, talker?: string): void => {
    const next = toggleIgnoreSessionEntry(watchSessions, ignoreSessions, talker, name);
    setWatchSessions(next.watch);
    setIgnoreSessions(next.ignore);
    if (talker) {
      setMentionOnlySessions((current) =>
        current.includes(talker) ? normalizeMentionOnlySessions(current.filter((item) => item !== talker)) : current,
      );
    }
  };

  const handleToggleMentionOnlySession = (talker: string, name: string | undefined): void => {
    const target = talker.trim();
    if (!target) return;
    if (mentionOnlyList.includes(target)) {
      setMentionOnlySessions(mentionOnlyList.filter((item) => item !== target));
      return;
    }
    setMentionOnlySessions(normalizeMentionOnlySessions([...mentionOnlyList, target]));
    // Mutual exclusion with ignoreSessions: enabling 仅 @我 clears the session
    // from the ignore list by both its exact talker and display name.
    const displayName = name?.trim() ?? '';
    const nextIgnore = ignoreSessions.filter((item) => item !== target && item !== displayName);
    if (nextIgnore.length !== ignoreSessions.length) setIgnoreSessions(nextIgnore);
  };

  const handleRemoveMentionOnly = (talker: string): void => {
    setMentionOnlySessions((current) => normalizeMentionOnlySessions(current.filter((item) => item !== talker)));
  };

  const handleRemoveWatch = (entry: string): void => {
    setWatchSessions((current) => current.filter((item) => item !== entry));
  };

  const handleRemoveIgnore = (entry: string): void => {
    setIgnoreSessions((current) => current.filter((item) => item !== entry));
  };

  const handleBackendChange = (next: string): void => {
    const previousBase = baseUrl.trim();
    const previousModel = model.trim();
    const nextPreset = BACKENDS.find((item) => item.id === next);
    setBackend(next);
    if (!previousBase || DEFAULT_BASE_URLS.has(previousBase)) setBaseUrl(nextPreset?.defaultBaseUrl ?? '');
    if (!previousModel || DEFAULT_MODELS.has(previousModel)) setModel(nextPreset?.defaultModel ?? '');
  };

  const handleAddNoiseKeyword = (raw: string): void => {
    const value = raw.trim();
    if (!value) return;
    setNoiseKeywords((current) => (current.includes(value) ? current : [...current, value]));
    setNoiseInput('');
  };

  const handleRemoveNoiseKeyword = (keyword: string): void => {
    setNoiseKeywords((current) => current.filter((item) => item !== keyword));
  };

  const handleAddSelfAlias = (raw: string): void => {
    const alias = Array.from(raw).slice(0, SELF_ALIAS_MAX_LENGTH).join('').trim();
    if (!alias) return;
    if (selfAliases.includes(alias)) {
      setSelfAliasInput('');
      return;
    }
    if (selfAliases.length >= SELF_ALIASES_MAX) {
      pushToast('warn', '称呼数量已达上限');
      return;
    }
    setSelfAliases((current) => [...current, alias]);
    setSelfAliasInput('');
  };

  const handleRemoveSelfAlias = (alias: string): void => {
    setSelfAliases((current) => current.filter((item) => item !== alias));
  };

  const handleSaveConfig = async (): Promise<void> => {
    setFormError(null);
    if (!Number.isFinite(intervalMinutes) || intervalMinutes < 1) {
      setFormError('同步间隔必须大于等于 1 分钟');
      return;
    }
    if (!Number.isFinite(maxSessions) || maxSessions < 1) {
      setFormError('单次最多扫描会话数必须大于等于 1');
      return;
    }
    const safeIgnore = uniqueSessionNames(ignoreSessions);
    const safeWatch = uniqueSessionNames(watchSessions).filter((entry) => !safeIgnore.includes(entry));
    const safeRemindersListName = remindersListName.trim().slice(0, 64) || DEFAULT_REMINDERS_LIST_NAME;
    const update: ConfigUpdate = {
      enabled,
      backend,
      model: model.trim(),
      base_url: baseUrl.trim(),
      interval_minutes: sanitizeNumber(intervalMinutes, 15, 1, 1440),
      quiet_hours_start: snapWholeHour(quietStart),
      quiet_hours_end: snapWholeHour(quietEnd),
      max_sessions: sanitizeNumber(maxSessions, 30, 1, 200),
      watch_sessions: safeWatch,
      ignore_sessions: safeIgnore,
      notifications_enabled: notificationsEnabled,
      extract_strictness: extractStrictness,
      noise_keywords: noiseKeywords,
      selfAliases: normalizeSelfAliases(selfAliases),
      mentionOnlySessions: mentionOnlyList,
      selfRoleProfile: normalizeSelfRoleProfile(selfRoleProfile),
      vision_enabled: visionEnabled,
      vision_model: visionModel.trim(),
      vision_max_images_per_sync: sanitizeNumber(visionMaxImagesPerSync, 6, 1, 20),
      reminders_enabled: remindersEnabled,
      reminders_list_name: safeRemindersListName,
      attachment_extract_enabled: attachmentExtractEnabled,
    };
    const key = apiKeyInput.trim();
    if (key) update.api_key = key;
    setSubmittingConfig(true);
    try {
      const saved = await saveConfig(update);
      if (saved) {
        applyConfigToForm(saved);
        setApiKeyInput('');
        setFormError(null);
      }
    } finally {
      setSubmittingConfig(false);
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
    if (dirty) return;
    await testLlm();
  };

  const handleSyncReminders = async (): Promise<void> => {
    const listName = remindersListName.trim().slice(0, 64) || config?.remindersListName || DEFAULT_REMINDERS_LIST_NAME;
    await syncReminders({ force: true, listName });
  };

  const mcpBinaryPath =
    hostStatus?.mcpBinaryPath && isSafeMcpPath(hostStatus.mcpBinaryPath) ? hostStatus.mcpBinaryPath : null;
  const mcpSocketArg =
    hostStatus?.mcpSocketArg && isSafeMcpPath(hostStatus.mcpSocketArg) ? hostStatus.mcpSocketArg : null;
  const mcpReady =
    Boolean(mcpBinaryPath) && (providerMode === 'mock' || Boolean(hostStatus?.mcpBinaryAvailable));
  const mcpPrompt = useMemo(() => {
    if (!mcpReady || !mcpBinaryPath) return '';
    try {
      return buildMcpSetupPrompt(mcpBinaryPath, mcpSocketArg);
    } catch {
      return '';
    }
  }, [mcpReady, mcpBinaryPath, mcpSocketArg]);

  const flashMcpCopied = (key: 'prompt' | 'json', setter: (value: boolean) => void): void => {
    setter(true);
    const timers = mcpCopyTimersRef.current;
    const existing = timers[key];
    if (existing) clearTimeout(existing);
    timers[key] = setTimeout(() => {
      timers[key] = null;
      setter(false);
    }, 2000);
  };

  const handleCopyMcpPrompt = async (): Promise<void> => {
    if (!mcpReady || !mcpPrompt) return;
    const copied = await copyTextToClipboard(mcpPrompt);
    if (!mcpMountedRef.current) return;
    if (copied) {
      flashMcpCopied('prompt', setCopiedMcpPrompt);
      pushToast('success', '已复制 AI 配置提示词，发送给你的 AI 即可配置');
    } else {
      pushToast('error', '复制失败，请检查剪贴板权限后重试');
    }
  };

  const handleCopyMcpJson = async (): Promise<void> => {
    if (!mcpReady || !mcpBinaryPath) return;
    let payload = '';
    try {
      payload = buildMcpJsonConfig(mcpBinaryPath, mcpSocketArg);
    } catch {
      pushToast('error', '程序路径无效，无法生成配置');
      return;
    }
    const copied = await copyTextToClipboard(payload);
    if (!mcpMountedRef.current) return;
    if (copied) {
      flashMcpCopied('json', setCopiedMcpJson);
      pushToast('success', '已复制 MCP JSON 配置');
    } else {
      pushToast('error', '复制失败，请检查剪贴板权限后重试');
    }
  };

  const handleReset = (): void => {
    if (config) applyConfigToForm(config);
    setFormError(null);
  };

  const sortedRuns = useMemo(() => {
    return [...syncRuns].sort((a, b) => {
      const ta = a.startedAt ? new Date(a.startedAt).getTime() : 0;
      const tb = b.startedAt ? new Date(b.startedAt).getTime() : 0;
      return tb - ta;
    });
  }, [syncRuns]);

  const apiKeyPlaceholder = config?.apiKeySet
    ? `已保存${config.apiKeyMasked ? ` ${config.apiKeyMasked}` : ''} · 留空不修改`
    : backend === 'ollama'
      ? 'Ollama 可留空'
      : 'sk-…';

  const effectiveSaving = savingConfig || submittingConfig;
  const showFooter = dirty || Boolean(formError) || effectiveSaving;
  const footerPresence = usePresence(showFooter, {
    exitMs: 180,
    value: { formError, dirty, hasConfig: Boolean(config), savingConfig: effectiveSaving },
  });
  const footerExiting = footerPresence.phase === 'exiting';
  const footerView = footerPresence.presentValue ?? {
    formError,
    dirty,
    hasConfig: Boolean(config),
    savingConfig: effectiveSaving,
  };

  return (
    <section
      className="qq-settings"
      aria-label="系统设置"
      data-phase={viewPresence.phase}
      data-view-active="true"
      data-view-direction={viewDirection}
      onTransitionEnd={viewPresence.onTransitionEnd}
    >
      <header className="qq-paper__subhead">
        <div className="qq-paper__title-wrap">
          <span className="qq-paper__title-icon" aria-hidden="true">
            <Glyph name="settings" size={17} />
          </span>
          <h1 className="qq-paper__title">系统设置</h1>
        </div>
        <div className="qq-paper__actions">
          <button type="button" className="qq-btn qq-btn--ghost qq-btn--sm" onClick={() => void refreshAll()} title="刷新状态">
            <Glyph name="refresh" size={13} />
            <span>刷新状态</span>
          </button>
        </div>
      </header>

      <nav className="qq-settings__tabs" role="tablist" aria-label="设置分类" ref={tabsRef}>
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
        <span
          className="qq-slide-indicator"
          style={tabIndicator.style}
          data-ready={tabIndicator.ready ? 'true' : 'false'}
          aria-hidden="true"
        />
      </nav>

      <div className="qq-settings__scroll">
        {!connected && providerMode === 'live' ? (
          <div className="qq-banner qq-banner--offline qq-banner--inline" role="alert">
            <span className="qq-banner__badge">离线</span>
            <span className="qq-banner__text">{connectionError ?? '核心服务未连接。'}</span>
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
              <h2 className="qq-card__title">微信本地数据库</h2>
            </div>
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
                  {wechat?.wechatReady || health?.wechatReady ? '就绪' : '未就绪'}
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
                  <span>数据库密钥（{wechat.keys.length}）</span>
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
                <span className="qq-image-key-summary__label">V2 图片密钥</span>
                <span className={`qq-image-key-status${wechat?.imageKeySet ? ' is-set' : ''}`}>
                  {wechat?.imageKeySet
                    ? `已存钥匙串${wechat.imageKeyMasked ? ` · ${wechat.imageKeyMasked}` : ''}`
                    : '未配置'}
                </span>
              </summary>
              <div className="qq-image-key-panel">
                <div className="qq-field">
                  <label htmlFor="wx-image-key">V2 图片密钥</label>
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
                    placeholder="粘贴 V2 图片密钥"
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
                    title="自动识别 V2 图片密钥"
                  >
                    <Glyph name="sparkle" size={12} />
                    <span>{imageKeySaving ? '识别中…' : '自动识别'}</span>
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
                ) : null}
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
                    placeholder="粘贴 64 位十六进制密钥"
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
                ) : null}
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
              <h2 className="qq-card__title">AI 模型与提取配置</h2>
            </div>
            {config?.apiKeySet ? (
              <span className="qq-pill-tag qq-pill-tag--ok">
                <Glyph name="lock" size={11} />
                API Key 已保存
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
                <label htmlFor="llm-api-key">API Key{backend === 'ollama' ? '（Ollama 可留空）' : ''}</label>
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
              </div>
            </div>

            <div className="qq-card__actions">
              <button
                type="button"
                className="qq-btn"
                disabled={testingLlm || dirty}
                title={dirty ? '请先保存配置' : '测试 AI 引擎连接'}
                onClick={() => void handleTestLlm()}
              >
                <Glyph name="sparkle" size={14} />
                <span>{testingLlm ? '测试中…' : '测试连接'}</span>
              </button>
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
                </div>
                <TagInput
                  values={noiseKeywords}
                  input={noiseInput}
                  onInputChange={setNoiseInput}
                  onAdd={handleAddNoiseKeyword}
                  onRemove={handleRemoveNoiseKeyword}
                  placeholder="添加降噪关键词，按回车确认"
                  ariaLabel="添加降噪关键词"
                  listAriaLabel="自定义降噪关键词"
                  chipClass="qq-chip--keyword"
                  removeLabelPrefix="移除关键词："
                  maxLength={64}
                />
                {supportsDismissFeedback(health) ? (
                  <div className="qq-feedback-manage-row">
                    <span className="qq-feedback-manage-row__count">非待办记录 · {feedbackTotal} 条</span>
                    <button
                      type="button"
                      className="qq-btn qq-btn--sm qq-btn--ghost qq-feedback-manage-row__btn"
                      onClick={openFeedbackManager}
                    >
                      管理记录 ›
                    </button>
                  </div>
                ) : null}
              </div>
            </div>

            <div className="qq-extract-box qq-self-alias-box">
              <div className="qq-extract-box__row qq-extract-box__row--stack">
                <div className="qq-extract-box__label">
                  <strong>
                    <Glyph name="chat" size={13} />
                    我的自定义称呼
                  </strong>
                </div>
                <TagInput
                  values={selfAliases}
                  input={selfAliasInput}
                  onInputChange={setSelfAliasInput}
                  onAdd={handleAddSelfAlias}
                  onRemove={handleRemoveSelfAlias}
                  placeholder="例如：蒋工, 小蒋（按回车添加）"
                  ariaLabel="我的自定义称呼"
                  listAriaLabel="我的自定义称呼"
                  chipClass="qq-chip--alias"
                  removeLabelPrefix="移除称呼："
                  maxLength={SELF_ALIAS_MAX_LENGTH}
                  maxCount={SELF_ALIASES_MAX}
                  capPlaceholder="已达上限"
                />
              </div>
            </div>

            <div className="qq-extract-box qq-role-profile-box">
              <div className="qq-extract-box__row qq-extract-box__row--stack">
                <div className="qq-extract-box__label">
                  <label className="qq-self-alias-label" htmlFor="llm-role-profile">
                    <Glyph name="manual" size={13} />
                    我的角色与工作视角
                  </label>
                </div>
                <textarea
                  id="llm-role-profile"
                  className="qq-input qq-textarea qq-role-profile-input"
                  rows={3}
                  value={selfRoleProfile}
                  onChange={(event) => setSelfRoleProfile(event.target.value)}
                  onKeyDown={(event) => {
                    if (
                      event.key === 'Enter' &&
                      (event.nativeEvent.isComposing || event.keyCode === 229 || roleComposingRef.current)
                    ) {
                      event.preventDefault();
                    }
                  }}
                  onCompositionStart={() => {
                    roleComposingRef.current = true;
                  }}
                  onCompositionEnd={() => {
                    roleComposingRef.current = false;
                  }}
                  placeholder="例如：安全售后工程师，负责客户设备维保续期、告警排查与策略放通"
                  maxLength={SELF_ROLE_PROFILE_MAX}
                  autoComplete="off"
                  spellCheck={false}
                />
                <span className="qq-form-counter" aria-label="字数统计">
                  {Array.from(selfRoleProfile).length}/{SELF_ROLE_PROFILE_MAX}
                </span>
              </div>
            </div>

            <div className="qq-extract-box qq-media-box" aria-label="媒体内容识别">
              <div className="qq-extract-box__row">
                <div className="qq-extract-box__label">
                  <strong>
                    <Glyph name="file" size={13} />
                    媒体内容识别
                  </strong>
                </div>
                <div className="qq-media-box__toggles">
                  <label className="qq-inline-switch">
                    <span>解析文档附件</span>
                    <Switch
                      checked={attachmentExtractEnabled}
                      onChange={setAttachmentExtractEnabled}
                      label="解析文档附件"
                    />
                  </label>
                  <label className="qq-inline-switch">
                    <span>识别聊天图片</span>
                    <Switch checked={visionEnabled} onChange={setVisionEnabled} label="识别聊天图片" />
                  </label>
                </div>
              </div>
              <Collapsible open={visionEnabled}>
                <div className="qq-form-grid qq-media-box__grid">
                  <div className="qq-field">
                    <label htmlFor="llm-vision-model">独立识图模型</label>
                    <input
                      id="llm-vision-model"
                      className="qq-input"
                      type="text"
                      value={visionModel}
                      onChange={(event) => setVisionModel(event.target.value)}
                      onKeyDown={(event) => {
                        if (
                          event.key === 'Enter' &&
                          (event.nativeEvent.isComposing || event.keyCode === 229 || visionComposingRef.current)
                        ) {
                          event.preventDefault();
                        }
                      }}
                      onCompositionStart={() => {
                        visionComposingRef.current = true;
                      }}
                      onCompositionEnd={() => {
                        visionComposingRef.current = false;
                      }}
                      placeholder="留空复用主模型"
                      autoComplete="off"
                      spellCheck={false}
                      maxLength={128}
                    />
                  </div>
                  <div className="qq-field">
                    <label htmlFor="llm-vision-max">单次同步最多识图数</label>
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
              </Collapsible>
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
                <Glyph name="lookback" size={17} />
              </span>
              <h2 className="qq-card__title">同步策略</h2>
            </div>
            <label className="qq-inline-switch">
              <span>启用自动同步</span>
              <Switch checked={enabled} onChange={setEnabled} label="启用自动同步" />
            </label>
          </header>
          <div className="qq-card__body">
            <div className="qq-form-grid qq-form-grid--2">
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
                <select
                  id="sync-quiet-start"
                  className="qq-input"
                  value={quietStart}
                  onChange={(event) => setQuietStart(event.target.value)}
                >
                  {QUIET_HOURS.map((hour) => (
                    <option key={hour} value={hour}>
                      {hour}
                    </option>
                  ))}
                </select>
              </div>
              <div className="qq-field">
                <label htmlFor="sync-quiet-end">免打扰结束</label>
                <select
                  id="sync-quiet-end"
                  className="qq-input"
                  value={quietEnd}
                  onChange={(event) => setQuietEnd(event.target.value)}
                >
                  {QUIET_HOURS.map((hour) => (
                    <option key={hour} value={hour}>
                      {hour}
                    </option>
                  ))}
                </select>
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
            </div>

            <div className="qq-chip-row">
              <div className="qq-chips-label">已关注会话 · {watchSessions.length}</div>
              {watchSessions.length > 0 ? (
                <div className="qq-chips" aria-label="已关注会话">
                  {watchSessions.map((entry) => {
                    const displayName = resolveSessionLabel(entry, wechatSessionNames);
                    return (
                      <span key={entry} className="qq-chip qq-chip--watch" data-watch-talker={entry}>
                        <span className="qq-chip__name" title={displayName}>
                          {displayName}
                        </span>
                        <button
                          type="button"
                          className="qq-chip__remove"
                          aria-label={`移除关注：${displayName}`}
                          title={`移除关注：${displayName}`}
                          onClick={() => handleRemoveWatch(entry)}
                        >
                          ×
                        </button>
                      </span>
                    );
                  })}
                </div>
              ) : null}
            </div>

            <div className="qq-chip-row">
              <div className="qq-chips-label">已屏蔽会话 · {ignoreSessions.length}</div>
              {ignoreSessions.length > 0 ? (
                <div className="qq-chips" aria-label="已屏蔽会话">
                  {ignoreSessions.map((entry) => {
                    const displayName = resolveSessionLabel(entry, wechatSessionNames);
                    return (
                      <span key={entry} className="qq-chip qq-chip--ignore" data-ignore-talker={entry}>
                        <span className="qq-chip__name" title={displayName}>
                          {displayName}
                        </span>
                        <button
                          type="button"
                          className="qq-chip__remove"
                          aria-label={`取消屏蔽：${displayName}`}
                          title={`取消屏蔽：${displayName}`}
                          onClick={() => handleRemoveIgnore(entry)}
                        >
                          ×
                        </button>
                      </span>
                    );
                  })}
                </div>
              ) : null}
            </div>

            <div className="qq-chip-row qq-chip-row--mention">
              <div className="qq-chips-label">仅 @我 群聊 · {mentionOnlyList.length}</div>
              {mentionOnlyList.length > 0 ? (
                <div className="qq-chips" aria-label="仅 @我 群聊">
                  {mentionOnlyList.map((talker) => {
                    const displayName = wechatSessionNames.get(talker) ?? talker;
                    return (
                      <span key={talker} className="qq-chip qq-chip--mention" data-mention-talker={talker}>
                        <span className="qq-chip__name" title={displayName}>
                          {displayName}
                        </span>
                        <button
                          type="button"
                          className="qq-chip__remove"
                          aria-label={`移除仅 @我：${displayName}`}
                          title={`移除仅 @我：${displayName}`}
                          onClick={() => handleRemoveMentionOnly(talker)}
                        >
                          ×
                        </button>
                      </span>
                    );
                  })}
                </div>
              ) : null}
            </div>

            <div className="qq-session-picker" aria-label="从微信会话选择">
              <div className="qq-session-picker__head">
                <div className="qq-session-picker__title">
                  <Glyph name="wechat" size={15} />
                  <strong>从微信会话选择</strong>
                </div>
                <button
                  type="button"
                  className="qq-btn qq-btn--ghost qq-btn--sm"
                  disabled={sessionsLoading}
                  onClick={() => void refreshWechatSessions({ limit: 80 })}
                  title="刷新微信会话列表"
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
                    placeholder="搜索会话或群名"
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
                <div className="qq-session-picker__state">暂无可读取的微信会话。</div>
              ) : visibleSessions.length === 0 ? (
                <div className="qq-session-picker__state">
                  {wechatSessions.length === 0 ? '没有可显示的微信会话' : '当前筛选下没有匹配的会话'}
                </div>
              ) : (
                <div className="qq-session-list" role="list" aria-label="微信会话列表">
                  {visibleSessions.map((session) => {
                    const name = session.name || session.talker;
                    const aliasName = session.nameSynthesized ? undefined : name;
                    const watching = sessionListHas(watchSessions, session.talker, aliasName);
                    const ignoring = sessionListHas(ignoreSessions, session.talker, aliasName);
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
                          <span className="qq-session-row__name" title={name}>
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
                          </span>
                        </span>
                        <span className="qq-session-row__actions">
                          <button
                            type="button"
                            className={`qq-btn qq-btn--sm qq-session-btn qq-session-btn--watch${watching ? ' is-active' : ''}`}
                            aria-pressed={watching}
                            title={watching ? `取消关注：${name}` : `关注会话：${name}`}
                            onClick={() => handleToggleWatchSession(aliasName, session.talker)}
                          >
                            {watching ? '已关注' : '+ 关注'}
                          </button>
                          <button
                            type="button"
                            className={`qq-btn qq-btn--sm qq-session-btn qq-session-btn--ignore${ignoring ? ' is-active' : ''}`}
                            aria-pressed={ignoring}
                            title={ignoring ? `取消屏蔽：${name}` : `屏蔽会话：${name}`}
                            onClick={() => handleToggleIgnoreSession(aliasName, session.talker)}
                          >
                            屏蔽
                          </button>
                          {session.isGroup ? (
                            <button
                              type="button"
                              className={`qq-btn qq-btn--sm qq-session-btn qq-session-btn--mention${mentionOnly ? ' is-active' : ''}`}
                              aria-pressed={mentionOnly}
                              title={mentionOnly ? `关闭仅 @我：${name}` : `仅 @我：${name}`}
                              onClick={() => handleToggleMentionOnlySession(session.talker, aliasName)}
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
                  系统通知
                </strong>
              </div>
              <div className="qq-notify-row__actions">
                <Switch checked={notificationsEnabled} onChange={setNotificationsEnabled} label="系统通知" />
                <button
                  type="button"
                  className="qq-btn qq-btn--sm"
                  disabled={sendingTestNotification}
                  onClick={() => void sendTestNotification()}
                  title="发送测试通知"
                >
                  <Glyph name="sparkle" size={12} />
                  <span>{sendingTestNotification ? '发送中…' : '测试通知'}</span>
                </button>
              </div>
            </div>

            <div className="qq-notify-row qq-reminders-panel" aria-label="Apple 提醒事项同步">
              <div className="qq-notify-row__text">
                <strong>
                  <Glyph name="calendar" size={13} />
                  Apple 提醒事项同步
                </strong>
              </div>
              <div className="qq-notify-row__actions">
                <Switch checked={remindersEnabled} onChange={setRemindersEnabled} label="Apple 提醒事项单向同步" />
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
                  title="同步到 Apple 提醒事项"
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
              <h2 className="qq-card__title">同步记录</h2>
            </div>
            <div className="qq-card__actions-right">
              <button type="button" className="qq-btn qq-btn--primary" disabled={syncing} onClick={() => void runSync('incremental')}>
                <Glyph name="sync" size={14} className={syncing ? 'qq-spin' : undefined} />
                <span>{syncing ? '同步中…' : '立即同步'}</span>
              </button>
              <button type="button" className="qq-btn" disabled={syncing} onClick={() => void runSync('rescan', 3)}>
                <Glyph name="lookback" size={14} />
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
                  <span
                    className="qq-sync-strip__fill"
                    data-scale-fill="true"
                    style={{ transform: `scaleX(${Math.max(4, syncProgress?.percent ?? 4) / 100})` }}
                  />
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
              <p className="qq-empty-line">暂无同步记录</p>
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
        <>
        <section className="qq-card qq-card--subtle">
          <header className="qq-card__head">
            <div className="qq-card__title-group">
              <span className="qq-card__icon">
                <Glyph name="settings" size={17} />
              </span>
              <h2 className="qq-card__title">运行环境</h2>
            </div>
            <span className={`qq-pill-tag${providerMode === 'mock' ? ' qq-pill-tag--mock' : connected ? ' qq-pill-tag--ok' : ' qq-pill-tag--warn'}`}>
              {providerMode === 'mock' ? 'Mock 离线预览' : connected ? '实时核心' : '核心离线'}
            </span>
          </header>
          <div className="qq-card__body">
            <dl className="qq-info-grid qq-info-grid--wide">
              <div>
                <dt>数据源</dt>
                <dd>{providerMode === 'mock' ? '内置 Mock 预览数据' : '本地核心服务'}</dd>
              </div>
              <div>
                <dt>核心状态</dt>
                <dd className={providerMode === 'mock' ? undefined : connected ? 'ok' : 'warn'}>
                  {providerMode === 'mock' ? '预览模式' : connected ? '在线' : '离线'}
                </dd>
              </div>
              <div>
                <dt>版本</dt>
                <dd>
                  App v{hostStatus?.appVersion ?? '1.9.0'}
                  {hostStatus?.coreVersion ? ` · Core v${hostStatus.coreVersion}` : ''}
                </dd>
              </div>
              <div>
                <dt>最近同步</dt>
                <dd>{health?.lastSync ? formatDateTime(health.lastSync) : '尚未同步'}</dd>
              </div>
            </dl>

            {previewToggleAllowed ? (
              <div className="qq-preview-row">
                <strong>Mock 预览模式</strong>
                <label className="qq-inline-switch">
                  <span>{providerMode === 'mock' ? '已开启' : '已关闭'}</span>
                  <Switch
                    checked={providerMode === 'mock'}
                    onChange={(next) => void setPreviewMode(next)}
                    label="切换开发预览模式"
                  />
                </label>
              </div>
            ) : null}
            {health?.version ? <p className="qq-form-hint">核心版本：{health.version}</p> : null}
          </div>
        </section>

        {/* 6. AI client MCP setup prompt */}
        <section className="qq-card qq-card--subtle" data-testid="mcp-setup-card">
          <header className="qq-card__head">
            <div className="qq-card__title-group">
              <span className="qq-card__icon">
                <Glyph name="sparkle" size={17} />
              </span>
              <h2 className="qq-card__title">AI 工具接入（MCP）</h2>
            </div>
            <span className={`qq-pill-tag${mcpReady ? ' qq-pill-tag--ok' : ' qq-pill-tag--warn'}`}>
              {mcpReady ? '已就绪' : '未检测到程序'}
            </span>
          </header>
          <div className="qq-card__body">
            <dl className="qq-info-grid qq-info-grid--wide qq-mcp-meta">
              <div>
                <dt>服务名称</dt>
                <dd>
                  <code>{MCP_SERVER_NAME}</code>
                </dd>
              </div>
              <div>
                <dt>程序路径</dt>
                <dd>
                  <code className="qq-mcp-path" title={mcpBinaryPath ?? ''}>
                    {mcpBinaryPath ?? '未检测到 wx-todo-mcp'}
                  </code>
                </dd>
              </div>
            </dl>
            <div className="qq-mcp-actions">
              <button
                type="button"
                className="qq-btn qq-btn--primary"
                disabled={!mcpReady}
                onClick={() => void handleCopyMcpPrompt()}
              >
                <Glyph name="sparkle" size={13} />
                <span>{copiedMcpPrompt ? '已复制提示词' : '复制 AI 配置提示词'}</span>
              </button>
              <button
                type="button"
                className="qq-btn"
                disabled={!mcpReady}
                onClick={() => void handleCopyMcpJson()}
              >
                <span>{copiedMcpJson ? '已复制 JSON' : '复制 JSON 配置'}</span>
              </button>
            </div>
            {mcpReady ? (
              <details className="qq-key-details qq-mcp-details">
                <summary>查看提示词内容</summary>
                <pre className="qq-mcp-preview">
                  <code>{mcpPrompt}</code>
                </pre>
              </details>
            ) : null}
          </div>
        </section>
        </>
        ) : null}
      </div>

      {footerPresence.mounted ? (
      <footer
        className="qq-settings__footer"
        aria-label="配置保存操作栏"
        data-phase={footerPresence.phase}
        inert={footerExiting || undefined}
        aria-hidden={footerExiting || undefined}
        onTransitionEnd={footerPresence.onTransitionEnd}
      >
        <div className="qq-settings__footer-status">
          {footerView.formError ? (
            <p className="qq-form-error qq-settings__footer-error" role="alert">
              {footerView.formError}
            </p>
          ) : footerView.dirty ? (
            <strong className="qq-dirty-flag">● 有未保存的修改</strong>
          ) : (
            <span className="qq-form-hint qq-form-hint--inline">
              {footerView.hasConfig ? '当前配置已同步' : '配置尚未加载'}
            </span>
          )}
        </div>
        <div className="qq-card__actions-right">
          {footerView.dirty && footerView.hasConfig ? (
            <button type="button" className="qq-btn qq-btn--ghost" disabled={footerExiting} onClick={handleReset}>
              还原修改
            </button>
          ) : null}
          <button
            type="button"
            className="qq-btn qq-btn--primary"
            disabled={footerView.savingConfig || !footerView.dirty || footerExiting}
            onClick={() => void handleSaveConfig()}
          >
            <Glyph name="check" size={13} />
            <span>{footerView.savingConfig ? '保存中…' : '保存配置'}</span>
          </button>
        </div>
      </footer>
      ) : null}
    </section>
  );
}
