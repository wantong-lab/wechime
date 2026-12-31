import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type MouseEvent,
  type TransitionEvent,
} from 'react';
import { parseCoreError, sanitizeCoreErrorMessage } from '../../api/client';
import type { Task, TaskDismissContextPreview } from '../../api/types';
import { useTopLayerEscape, type PresencePhase } from '../../motion';
import { resolveFeedbackAccount, useAppStore } from '../../stores/appStore';
import { Glyph } from '../../themes/qq-2007/icons';
import {
  DISMISS_KEYWORD_MAX,
  DISMISS_REASON_CHIPS,
  DISMISS_REASON_MAX,
  appendReasonChip,
  clampCodePoints,
  contextRoleLabel,
  countCodePoints,
  makeRequestId,
  supportsDismissFeedback,
} from '../../utils/feedback';
import { isWechatGroupTask } from '../../utils/tasks';

export interface DismissNoiseModalProps {
  task: Task;
  onClose: () => void;
  /** True while open; false during the presence exit phase. Defaults to `!exiting`. */
  open?: boolean;
  phase?: PresencePhase;
  exiting?: boolean;
  onTransitionEnd?: (event: TransitionEvent<HTMLElement>) => void;
}

/** Small Retro QQ dialog for marking a false-positive WeChat task as noise. */
export function DismissNoiseModal({
  task,
  onClose,
  open: openProp,
  phase,
  exiting: exitingProp,
  onTransitionEnd,
}: DismissNoiseModalProps) {
  const dismissTaskAsNoise = useAppStore((state) => state.dismissTaskAsNoise);
  const dismissTaskWithFeedback = useAppStore((state) => state.dismissTaskWithFeedback);
  const getTaskDismissContext = useAppStore((state) => state.getTaskDismissContext);
  const health = useAppStore((state) => state.health);
  const currentAccount = useAppStore((state) => resolveFeedbackAccount(state));
  const exiting = exitingProp ?? phase === 'exiting';
  const open = openProp ?? !exiting;
  const supportsV2Now = supportsDismissFeedback(health) && isWechatGroupTask(task);

  const [lockedUseV2, setLockedUseV2] = useState(supportsV2Now);
  const useV2 = lockedUseV2;
  const [reason, setReason] = useState('');
  const [muteChat, setMuteChat] = useState(false);
  const [noiseKeyword, setNoiseKeyword] = useState('');
  const [chatExpanded, setChatExpanded] = useState(false);
  const [moreExpanded, setMoreExpanded] = useState(false);
  const [reasonOnly, setReasonOnly] = useState(false);
  const [legacyInclude, setLegacyInclude] = useState(false);
  const [preview, setPreview] = useState<TaskDismissContextPreview | null>(null);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewLoaded, setPreviewLoaded] = useState(false);
  const [previewFailed, setPreviewFailed] = useState(false);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const [lockedRevision, setLockedRevision] = useState(task.taskRevision ?? '');
  const [lockedAccount, setLockedAccount] = useState(currentAccount);
  const [requestId, setRequestId] = useState(() => makeRequestId('dismiss'));
  const [error, setError] = useState<string | null>(null);
  const [errorNonce, setErrorNonce] = useState(0);
  const [submitting, setSubmitting] = useState(false);
  const submittingRef = useRef(false);
  const composingRef = useRef(false);
  const keywordComposingRef = useRef(false);
  const reasonInputRef = useRef<HTMLTextAreaElement | null>(null);
  const previewRef = useRef<TaskDismissContextPreview | null>(null);
  const previewGenRef = useRef(0);

  const chatName = task.chatName?.trim() || task.chatId?.trim() || '未知群聊';
  const canMuteChat = Boolean(task.chatId || task.chatName);

  // Reset local form state whenever the target task changes or the dialog reopens.
  const [formTaskId, setFormTaskId] = useState(task.id);
  const [formOpen, setFormOpen] = useState(open);
  if (formTaskId !== task.id || formOpen !== open) {
    setFormTaskId(task.id);
    setFormOpen(open);
    if (open) {
      setLockedUseV2(supportsV2Now);
      setReason('');
      setMuteChat(false);
      setNoiseKeyword('');
      setChatExpanded(false);
      setMoreExpanded(false);
      setReasonOnly(false);
      setLegacyInclude(false);
      setPreview(null);
      previewRef.current = null;
      setPreviewLoading(false);
      setPreviewLoaded(false);
      setPreviewFailed(false);
      setPreviewError(null);
      previewGenRef.current += 1;
      setLockedRevision(task.taskRevision ?? '');
      setLockedAccount(currentAccount);
      setRequestId(makeRequestId('dismiss'));
      setError(null);
      setSubmitting(false);
      submittingRef.current = false;
    }
  }

  // Session generation guard: a slow dismiss for task A must never close task B.
  const sessionKey = `${task.id}:${open ? 'open' : 'closed'}`;
  const sessionRef = useRef({ key: sessionKey, gen: 0 });
  if (sessionRef.current.key !== sessionKey) {
    sessionRef.current = { key: sessionKey, gen: sessionRef.current.gen + 1 };
  }

  // Capture the trigger element and restore focus as soon as we exit.
  const rootRef = useRef<HTMLDivElement | null>(null);
  const returnFocusRef = useRef<HTMLElement | null>(null);
  const wasOpenRef = useRef(false);
  if (open && !wasOpenRef.current) {
    returnFocusRef.current =
      typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
  }
  wasOpenRef.current = open;

  const restoreFocus = (): void => {
    const previous = returnFocusRef.current;
    returnFocusRef.current = null;
    if (!previous || !previous.isConnected || typeof previous.focus !== 'function') return;
    const root = rootRef.current;
    const current = typeof document !== 'undefined' ? document.activeElement : null;
    const focusInside = Boolean(root && current && root.contains(current));
    const focusOnBody = !current || current === document.body || current === document.documentElement;
    if (!focusInside && !focusOnBody) return;
    try {
      previous.focus();
    } catch {
      // non-layout test environments may not implement focus cleanly
    }
  };

  useEffect(() => {
    if (!open || exiting) restoreFocus();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, exiting]);

  useEffect(
    () => () => {
      restoreFocus();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  );

  // Default focus on the reason textarea in the v2 form.
  useEffect(() => {
    if (!open || exiting || !useV2) return;
    const el = reasonInputRef.current;
    if (el && typeof document !== 'undefined' && document.activeElement !== el) {
      try {
        el.focus();
      } catch {
        // ignore
      }
    }
  }, [open, exiting, useV2, task.id]);

  // The chat fold only exists while a reason is present.
  useEffect(() => {
    if (!reason.trim() && chatExpanded) setChatExpanded(false);
  }, [reason, chatExpanded]);

  const requestClose = (): void => {
    if (submittingRef.current || submitting || exiting) return;
    onClose();
  };

  useTopLayerEscape(
    open && !exiting,
    requestClose,
    () => composingRef.current || keywordComposingRef.current || submittingRef.current || submitting,
  );

  const showError = (message: string): void => {
    setError(sanitizeCoreErrorMessage(message));
    setErrorNonce((value) => value + 1);
  };

  const closeOnBackdrop = (event: MouseEvent<HTMLDivElement>): void => {
    if (exiting || submittingRef.current || submitting) return;
    if (event.target === event.currentTarget) onClose();
  };

  const loadPreview = async (): Promise<void> => {
    const capturedSession = sessionRef.current;
    const gen = ++previewGenRef.current;
    setPreviewLoading(true);
    setPreviewError(null);
    try {
      const result = await getTaskDismissContext(task.id, {
        expectedAccount: lockedAccount || undefined,
      });
      if (sessionRef.current !== capturedSession || previewGenRef.current !== gen) return;
      const previous = previewRef.current;
      if (!previous || previous.contextDigest !== result.contextDigest) {
        // A changed digest requires explicit legacy confirmation again.
        setLegacyInclude(false);
      }
      previewRef.current = result;
      setPreview(result);
      setPreviewLoaded(true);
      setPreviewFailed(false);
    } catch (err) {
      if (sessionRef.current !== capturedSession || previewGenRef.current !== gen) return;
      const parsed = parseCoreError(err);
      setPreviewFailed(true);
      setPreviewError(parsed.code === 'ACCOUNT_CHANGED' ? parsed.message : '未读取到关联聊天');
    } finally {
      if (sessionRef.current === capturedSession && previewGenRef.current === gen) {
        setPreviewLoading(false);
      }
    }
  };

  const toggleChatFold = (): void => {
    if (exiting || submittingRef.current) return;
    if (chatExpanded) {
      setChatExpanded(false);
      return;
    }
    setChatExpanded(true);
    void loadPreview();
  };

  const handleReasonChange = (value: string): void => {
    setReason(clampCodePoints(value, DISMISS_REASON_MAX));
  };

  const handleReasonKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>): void => {
    if (composingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      void submitV2();
    }
  };

  const handleKeywordChange = (value: string): void => {
    setNoiseKeyword(clampCodePoints(value, DISMISS_KEYWORD_MAX));
  };

  const submitOrdinary = async (): Promise<void> => {
    if (submittingRef.current || !open || exiting) return;
    const liveAccount = () => resolveFeedbackAccount(useAppStore.getState());
    if (liveAccount() !== lockedAccount) {
      showError('当前微信账号已切换，请关闭后重新核对');
      return;
    }
    const startedAccount = lockedAccount;
    const capturedSession = sessionRef.current;
    submittingRef.current = true;
    setSubmitting(true);
    setError(null);
    const ok = await dismissTaskAsNoise(task.id, {
      muteChat: muteChat && canMuteChat,
      noiseKeyword: noiseKeyword.trim() || undefined,
    });
    if (sessionRef.current !== capturedSession) return;
    submittingRef.current = false;
    setSubmitting(false);
    if (liveAccount() !== startedAccount) {
      showError('当前微信账号已切换，请关闭后重新核对');
      return;
    }
    if (ok) onClose();
    else showError('标记失败，请稍后重试');
  };

  const submitV2 = async (): Promise<void> => {
    if (submittingRef.current || !open || exiting) return;
    if (resolveFeedbackAccount(useAppStore.getState()) !== lockedAccount) {
      showError('当前微信账号已切换，请关闭后重新核对');
      return;
    }
    const cleanReason = reason.trim();
    if (!cleanReason) {
      // Leaving the optional reason empty intentionally uses ordinary dismissal.
      await submitOrdinary();
      return;
    }
    if (!supportsDismissFeedback(health)) {
      showError('当前版本暂不支持保存原因，请升级后重试');
      return;
    }
    if (countCodePoints(cleanReason) > DISMISS_REASON_MAX) {
      showError('原因最多 160 个字');
      return;
    }
    let contextMode: 'fresh' | 'preview_matched' | 'reason_only' = 'fresh';
    let expectedContextDigest: string | undefined;
    let includeLegacyContext = false;
    if (reasonOnly || previewFailed) {
      contextMode = 'reason_only';
    } else if (preview && preview.contextStatus === 'unavailable') {
      contextMode = 'reason_only';
    } else if (chatExpanded) {
      if (!preview) {
        contextMode = previewLoading ? 'reason_only' : 'fresh';
      } else {
        contextMode = 'preview_matched';
        expectedContextDigest = preview.contextDigest;
        includeLegacyContext = preview.contextStatus === 'legacy_unverified' && legacyInclude;
      }
    }
    const capturedSession = sessionRef.current;
    submittingRef.current = true;
    setSubmitting(true);
    setError(null);
    const outcome = await dismissTaskWithFeedback(task.id, {
      reason: cleanReason,
      contextMode,
      expectedTaskRevision: lockedRevision,
      expectedContextDigest,
      includeLegacyContext,
      muteChat: muteChat && canMuteChat,
      noiseKeyword: noiseKeyword.trim() || undefined,
      requestId,
      initialAccount: lockedAccount || undefined,
    });
    if (sessionRef.current !== capturedSession) return;
    submittingRef.current = false;
    setSubmitting(false);
    if (outcome.ok) {
      onClose();
      return;
    }
    if (outcome.code === 'CONTEXT_CHANGED') {
      showError('关联聊天已更新，请重新确认');
      void loadPreview();
      return;
    }
    if (outcome.code === 'TASK_CHANGED') {
      showError('待办已更新，请关闭后重新打开');
      return;
    }
    if (outcome.code === 'ACCOUNT_CHANGED') {
      showError(outcome.message || '当前微信账号已切换，请关闭后重新核对');
      return;
    }
    showError(sanitizeCoreErrorMessage(outcome.message || '', outcome.code) || '标记失败，请稍后重试');
  };

  const handleSubmit = async (event: FormEvent<HTMLFormElement>): Promise<void> => {
    event.preventDefault();
    if (useV2) await submitV2();
    else await submitOrdinary();
  };

  const moreSummary = [
    muteChat && canMuteChat ? '将屏蔽会话' : '',
    noiseKeyword.trim() ? '将添加关键词' : '',
  ]
    .filter(Boolean)
    .join(' · ');
  const moreLabel = moreExpanded
    ? '▾ 更多降噪选项'
    : `▸ 更多降噪选项${moreSummary ? ` · ${moreSummary}` : ''}`;
  const chatLabel = chatExpanded
    ? previewLoaded && preview
      ? `▾ 关联聊天 · ${preview.messages.length} 条`
      : '▾ 关联聊天'
    : '▸ 关联聊天';

  return (
    <div
      ref={rootRef}
      className="qq-dialog-backdrop"
      data-phase={phase}
      inert={exiting || undefined}
      aria-hidden={exiting || undefined}
      onTransitionEnd={onTransitionEnd}
      onMouseDown={closeOnBackdrop}
    >
      <form
        className="qq-dialog qq-dismiss-modal"
        role="dialog"
        aria-modal="true"
        aria-label="标记非待办"
        data-mode={useV2 ? 'v2' : 'legacy'}
        data-phase={phase}
        inert={exiting || undefined}
        aria-hidden={exiting || undefined}
        onTransitionEnd={onTransitionEnd}
        onSubmit={(event) => void handleSubmit(event)}
        onMouseDown={(event) => event.stopPropagation()}
      >
        <header className="qq-dialog__titlebar">
          <span className="qq-dialog__title-icon" aria-hidden="true">
            <Glyph name="todo" size={14} />
          </span>
          <span className="qq-dialog__title">标记为非待办</span>
          <button
            type="button"
            className="qq-dialog__close"
            aria-label="关闭非待办窗口"
            title="关闭 (Esc)"
            disabled={exiting || submitting}
            onClick={requestClose}
          >
            <Glyph name="close" size={11} />
          </button>
        </header>

        <div className="qq-dialog__body qq-dismiss-modal__body">
          <div className="qq-dismiss-task">
            <p className="qq-dismiss-task__title" title={task.title}>
              {task.title}
            </p>
            <p className="qq-dismiss-task__meta">
              <Glyph name="wechat" size={12} />
              <span>来源会话：{chatName}</span>
            </p>
          </div>

          {useV2 ? (
            <>
              <div className="qq-dismiss-reason-field">
                <div className="qq-dismiss-label-row">
                  <label htmlFor="dismiss-reason" className="qq-dismiss-label">
                    原因（可选，供 AI 参考）
                  </label>
                  <span className="qq-form-counter" aria-label="字数统计">
                    {countCodePoints(reason)}/{DISMISS_REASON_MAX}
                  </span>
                </div>
                <textarea
                  id="dismiss-reason"
                  ref={reasonInputRef}
                  className="qq-input qq-textarea qq-dismiss-reason"
                  rows={3}
                  value={reason}
                  onChange={(event) => handleReasonChange(event.target.value)}
                  onKeyDown={handleReasonKeyDown}
                  onCompositionStart={() => {
                    composingRef.current = true;
                  }}
                  onCompositionEnd={() => {
                    composingRef.current = false;
                  }}
                  placeholder="例如：报价和合同由销售负责，我只负责技术方案"
                  autoComplete="off"
                  spellCheck={false}
                />
                <div className="qq-dismiss-chips" role="group" aria-label="快捷选项">
                  {DISMISS_REASON_CHIPS.map((chip) => (
                    <button
                      key={chip}
                      type="button"
                      className="qq-dismiss-chip"
                      disabled={exiting || submitting}
                      onClick={() => setReason((current) => appendReasonChip(current, chip))}
                    >
                      {chip}
                    </button>
                  ))}
                </div>
              </div>

              {reason.trim() ? (
                <div className="qq-dismiss-fold">
                  <button
                    type="button"
                    className="qq-dismiss-fold__trigger"
                    aria-expanded={chatExpanded}
                    disabled={exiting || submitting}
                    onClick={toggleChatFold}
                  >
                    {chatLabel}
                  </button>
                  {chatExpanded ? (
                    <div className="qq-dismiss-fold__panel">
                      {previewLoading && !preview ? (
                        <p className="qq-dismiss-status">读取中…</p>
                      ) : null}
                      {previewError ? (
                        <p className="qq-dismiss-status qq-dismiss-status--error">{previewError}</p>
                      ) : null}
                      {previewLoaded && preview ? (
                        <>
                          {!reasonOnly && preview.messages.length > 0 ? (
                            <ul className="qq-dismiss-snippets">
                              {preview.messages.map((message, index) => (
                                <li
                                  key={`${message.seq}-${index}`}
                                  className={`qq-dismiss-snippet${message.isAnchor ? ' is-anchor' : ''}`}
                                >
                                  <span className="qq-dismiss-snippet__role">
                                    {contextRoleLabel(message)}
                                  </span>
                                  <span className="qq-dismiss-snippet__text">{message.content}</span>
                                </li>
                              ))}
                            </ul>
                          ) : null}
                          {!reasonOnly &&
                          preview.contextStatus === 'legacy_unverified' ? (
                            <label className="qq-dismiss-check qq-dismiss-check--inline">
                              <input
                                type="checkbox"
                                checked={legacyInclude}
                                disabled={exiting || submitting}
                                onChange={(event) => setLegacyInclude(event.target.checked)}
                              />
                              <span>附带此旧片段</span>
                            </label>
                          ) : null}
                          {preview.contextStatus === 'unavailable' &&
                          preview.messages.length === 0 ? (
                            <p className="qq-dismiss-status">未读取到关联聊天</p>
                          ) : null}
                          <label className="qq-dismiss-check qq-dismiss-check--inline">
                            <input
                              type="checkbox"
                              checked={reasonOnly}
                              disabled={exiting || submitting}
                              onChange={(event) => setReasonOnly(event.target.checked)}
                            />
                            <span>仅保存原因</span>
                          </label>
                        </>
                      ) : null}
                    </div>
                  ) : null}
                </div>
              ) : null}

              <div className="qq-dismiss-fold">
                <button
                  type="button"
                  className="qq-dismiss-fold__trigger"
                  aria-expanded={moreExpanded}
                  disabled={exiting || submitting}
                  onClick={() => setMoreExpanded((value) => !value)}
                >
                  {moreLabel}
                </button>
                {moreExpanded ? (
                  <div className="qq-dismiss-fold__panel">
                    <label className={`qq-dismiss-check${canMuteChat ? '' : ' is-disabled'}`}>
                      <input
                        type="checkbox"
                        checked={muteChat && canMuteChat}
                        disabled={!canMuteChat || exiting || submitting}
                        onChange={(event) => setMuteChat(event.target.checked)}
                      />
                      <span>同时屏蔽会话「{chatName}」</span>
                    </label>
                    <div className="qq-field">
                      <label htmlFor="dismiss-noise-keyword">降噪关键词（可选）</label>
                      <input
                        id="dismiss-noise-keyword"
                        className="qq-input"
                        type="text"
                        value={noiseKeyword}
                        onChange={(event) => handleKeywordChange(event.target.value)}
                        onKeyDown={(event) => {
                          if (
                            event.key === 'Enter' &&
                            (event.nativeEvent.isComposing || event.keyCode === 229 || keywordComposingRef.current)
                          ) {
                            event.preventDefault();
                          }
                        }}
                        onCompositionStart={() => {
                          keywordComposingRef.current = true;
                        }}
                        onCompositionEnd={() => {
                          keywordComposingRef.current = false;
                        }}
                        placeholder="如：打卡 / 接龙"
                        maxLength={DISMISS_KEYWORD_MAX}
                        onFocus={(event) => event.currentTarget.removeAttribute('maxlength')}
                        onBlur={(event) =>
                          event.currentTarget.setAttribute('maxlength', String(DISMISS_KEYWORD_MAX))
                        }
                        autoComplete="off"
                        spellCheck={false}
                      />
                    </div>
                  </div>
                ) : null}
              </div>
            </>
          ) : (
            <>
              <label className={`qq-dismiss-check${canMuteChat ? '' : ' is-disabled'}`}>
                <input
                  type="checkbox"
                  checked={muteChat && canMuteChat}
                  disabled={!canMuteChat || exiting || submitting}
                  onChange={(event) => setMuteChat(event.target.checked)}
                />
                <span>同时屏蔽会话「{chatName}」</span>
              </label>

              <div className="qq-field">
                <label htmlFor="dismiss-noise-keyword">降噪关键词（可选）</label>
                <input
                  id="dismiss-noise-keyword"
                  className="qq-input"
                  type="text"
                  value={noiseKeyword}
                  onChange={(event) => handleKeywordChange(event.target.value)}
                  onKeyDown={(event) => {
                    if (
                      event.key === 'Enter' &&
                      (event.nativeEvent.isComposing || event.keyCode === 229 || keywordComposingRef.current)
                    ) {
                      event.preventDefault();
                    }
                  }}
                  onCompositionStart={() => {
                    keywordComposingRef.current = true;
                  }}
                  onCompositionEnd={() => {
                    keywordComposingRef.current = false;
                  }}
                  placeholder="如：打卡 / 接龙"
                  maxLength={DISMISS_KEYWORD_MAX}
                  onFocus={(event) => event.currentTarget.removeAttribute('maxlength')}
                  onBlur={(event) =>
                    event.currentTarget.setAttribute('maxlength', String(DISMISS_KEYWORD_MAX))
                  }
                  autoComplete="off"
                  spellCheck={false}
                />
              </div>
            </>
          )}

          {error ? (
            <p key={errorNonce} className="qq-form-error qq-shake-error" role="alert">
              {error}
            </p>
          ) : null}
        </div>

        <footer className="qq-dialog__foot">
          <span className="qq-dialog__foot-hint" />
          <div className="qq-dialog__actions">
            <button
              type="button"
              className="qq-btn qq-btn--sm"
              onClick={requestClose}
              disabled={submitting || exiting}
            >
              取消
            </button>
            <button type="submit" className="qq-btn qq-btn--primary qq-btn--sm" disabled={submitting || exiting}>
              <Glyph name="check" size={12} />
              <span>{submitting ? '处理中…' : '确认非待办'}</span>
            </button>
          </div>
        </footer>
      </form>
    </div>
  );
}

export default DismissNoiseModal;
